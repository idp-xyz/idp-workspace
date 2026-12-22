package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// The knowledge pages' routes (ADR-0001 D35; the agreement docs/adr/kb5-api.md): "my knowledge base", the managers' page, the document
// page. Like "my memory" (D21) they are not under a workspace, and every call to idp-cmi carries the member's own token (forward or
// exchanged), never a service credential: idp-cmi decides what the member may see and write, the Workspace adds nothing to it. It
// keeps no copy of any document or report.
//
// What the Workspace itself does: it refuses an upload over the limit before idp-cmi hears of it, it streams (an original is
// never held in memory), it lets nothing but a few known query parameters through (naming another member's personal base is not
// something a page may ask), it sets the headers of a download itself, and it tells idp-cmi's refusals without idp-cmi's insides.

const (
	// KnowledgeMaxOriginal is the most one original may be (the agreement: 50 MiB; idp-cmi's limit for the type may be lower).
	KnowledgeMaxOriginal = 50 << 20
	// KnowledgeMaxImport is the most one zip of an import may be: idp-cmi keeps the zip in its object store while it unpacks it and takes
	// at most 128 MiB (the lead's decision, so that one tenant cannot send more than idp-cmi's budgets take); what the zip holds once unpacked may be up to 1 GiB.
	KnowledgeMaxImport = 128 << 20
	// KnowledgeFileTransfer is how long an original's upload or download may take (the server's own read and write timeouts are one minute):
	// idp-cmi's own limit for a file, which the workspace does not outlast.
	KnowledgeFileTransfer = 10 * time.Minute
	// KnowledgeImportTransfer is how long the upload of a zip may take: idp-cmi gives an import a shorter limit than a file; to be aligned
	// with its number once its note gives one.
	KnowledgeImportTransfer = 5 * time.Minute
)

// kbID is what a document, report or import id may look like before it goes into a path to idp-cmi: no slash, no dots-only name.
var kbID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func kbPathID(r *http.Request, name string) (string, error) {
	id := r.PathValue(name)
	if !kbID.MatchString(id) {
		return "", transport.Fail(http.StatusNotFound, "NOT_FOUND", "no such object")
	}
	return url.PathEscape(id), nil
}

// the query parameters each route lets through (anything else, subject above all, is dropped)
var (
	kbListQuery   = []string{"knowledgeBase", "status", "docType", "owner", "reviewOverdue", "limit"}
	kbReportQuery = []string{"status", "knowledgeBase", "assignedToMe"}
	kbImportQuery = []string{"knowledgeBase", "pathPrefix", "docType", "validFrom", "owner", "reviewDue", "entities", "sensitivity"}
)

// the cursor of a page of an import's entries is the position idp-cmi gave as `next` (a whole number); the page size is 1 to 1000. The status of an
// import is paged by them, so they must reach idp-cmi; a value that is neither is refused here and never forwarded
var importCursor = regexp.MustCompile(`^[0-9]{1,9}$`)

func importPageQuery(r *http.Request) (string, error) {
	vals, err := url.ParseQuery(r.URL.RawQuery) // a query that does not parse is not quietly read as having no cursor
	if err != nil {
		return "", transport.Fail(http.StatusUnprocessableEntity, "INVALID", "the query does not parse")
	}
	q := url.Values{}
	if after := vals.Get("after"); after != "" {
		if !importCursor.MatchString(after) {
			return "", transport.Fail(http.StatusUnprocessableEntity, "INVALID", "after is the cursor a page gave (next): a whole number")
		}
		q.Set("after", after)
	}
	if limit := vals.Get("limit"); limit != "" {
		n, err := strconv.Atoi(limit)
		if err != nil || n < 1 || n > 1000 || strconv.Itoa(n) != limit {
			return "", transport.Fail(http.StatusUnprocessableEntity, "INVALID", "limit is a whole number from 1 to 1000")
		}
		q.Set("limit", limit)
	}
	if len(q) == 0 {
		return "", nil
	}
	return "?" + q.Encode(), nil
}

func kbQuery(r *http.Request, allowed []string) string {
	q := url.Values{}
	for _, k := range allowed {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// cmiJSON is one JSON request to idp-cmi for the member; its answer passes through, a refusal is told by systemProblem.
func (a *API) cmiJSON(r *http.Request, p authorization.Principal, method, path string, body any, header map[string]string) (int, any, error) {
	ds, err := a.cmi()
	if err != nil {
		return 0, nil, err
	}
	var rd io.Reader
	length := int64(-1)
	hdr := map[string]string{"Accept": "application/json"}
	for k, v := range header {
		hdr[k] = v
	}
	if body != nil {
		raw, _ := json.Marshal(body)
		rd, length = bytes.NewReader(raw), int64(len(raw))
		hdr["Content-Type"] = "application/json"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	resp, f, err := ds.Open(ctx, p, method, path, hdr, rd, length)
	if resp == nil {
		return 0, nil, unreachable(f, err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return 0, nil, systemProblem("idp-cmi", resp.StatusCode, answer)
	}
	if len(bytes.TrimSpace(answer)) == 0 {
		return resp.StatusCode, nil, nil
	}
	if !json.Valid(answer) {
		return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-cmi answered something that is not JSON")
	}
	return resp.StatusCode, json.RawMessage(answer), nil
}

// unreachable is the problem for a request that could not be made: what is said never names idp-cmi's address.
func unreachable(f *dispatch.Failure, err error) error {
	var why error
	if f != nil {
		why = f.Cause
	}
	if f != nil && f.Status == 0 && err == nil {
		return transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "no credential to call idp-cmi with").Because(why)
	}
	return transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-cmi is unreachable").Because(why)
}

func (a *API) knowledgeRoutes(mux *routeMux) {
	member := authorization.RoleMember
	mux.Handle("GET /v1/knowledge/bases", a.role(a.knowledgeBases, member))
	mux.Handle("GET /v1/knowledge/documents", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		return a.cmiJSON(r, p, http.MethodGet, "/v1/knowledge/documents"+kbQuery(r, kbListQuery), nil, nil)
	}, member))
	mux.Handle("POST /v1/knowledge/documents", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		raw, err := readBody(r)
		if err != nil {
			return 0, nil, err
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil || doc == nil {
			return 0, nil, transport.Fail(http.StatusBadRequest, "BAD_REQUEST", "the body must be a JSON object")
		}
		return a.cmiJSON(r, p, http.MethodPost, "/v1/knowledge/documents", doc, nil)
	}, member))
	mux.Handle("GET /v1/knowledge/documents/{id}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		id, err := kbPathID(r, "id")
		if err != nil {
			return 0, nil, err
		}
		return a.cmiJSON(r, p, http.MethodGet, "/v1/knowledge/documents/"+id, nil, nil)
	}, member))
	mux.Handle("DELETE /v1/knowledge/documents/{id}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		id, err := kbPathID(r, "id")
		if err != nil {
			return 0, nil, err
		}
		q := ""
		if reason := workspace.PlainText(r.URL.Query().Get("reason"), 500); reason != "" {
			q = "?" + url.Values{"reason": {reason}}.Encode()
		}
		hdr := map[string]string{}
		if im := r.Header.Get("If-Match"); im != "" {
			hdr["If-Match"] = im
		}
		return a.cmiJSON(r, p, http.MethodDelete, "/v1/knowledge/documents/"+id+q, nil, hdr)
	}, member))
	mux.Handle("POST /v1/knowledge/documents/{id}/ingest", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		id, err := kbPathID(r, "id")
		if err != nil {
			return 0, nil, err
		}
		return a.cmiJSON(r, p, http.MethodPost, "/v1/knowledge/documents/"+id+"/ingest", nil, nil)
	}, member))
	mux.Handle("GET /v1/knowledge/documents/{id}/outline", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		id, err := kbPathID(r, "id")
		if err != nil {
			return 0, nil, err
		}
		return a.cmiJSON(r, p, http.MethodGet, "/v1/knowledge/documents/"+id+"/outline", nil, nil)
	}, member))
	mux.Handle("POST /v1/knowledge/documents/{id}/read", a.role(a.knowledgeRead, member))
	mux.Handle("POST /v1/knowledge/documents/{id}/reports", a.role(a.knowledgeReport, member))
	mux.Handle("PUT /v1/knowledge/documents/{id}/original", a.roleW(a.knowledgeUploadOriginal, member))
	mux.HandleFunc("GET /v1/knowledge/documents/{id}/original", a.knowledgeDownload)
	mux.Handle("POST /v1/knowledge/imports", a.roleW(a.knowledgeImport, member))
	mux.Handle("GET /v1/knowledge/imports/{id}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		id, err := kbPathID(r, "id")
		if err != nil {
			return 0, nil, err
		}
		q, err := importPageQuery(r)
		if err != nil {
			return 0, nil, err
		}
		return a.cmiJSON(r, p, http.MethodGet, "/v1/knowledge/imports/"+id+q, nil, nil)
	}, member))
	mux.Handle("GET /v1/knowledge/reports", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		return a.cmiJSON(r, p, http.MethodGet, "/v1/knowledge/reports"+kbQuery(r, kbReportQuery), nil, nil)
	}, member))
	mux.Handle("POST /v1/knowledge/reports/{id}/resolve", a.role(a.knowledgeResolve, member))
}

// knowledgeBases lists the knowledge bases the member can see, with what they may do in each (idp-cmi's member route, contract 1.8.0: the
// flags canWrite and canManage are decided there, in SQL, by the rules of the writes). The workspace adds no rule of its own: it passes
// the flags on, cleans the display name to plain text and leaves out an entry that is not a base. The pages use the flags to choose what to
// offer ("知识库管理" only with a base the member can manage, an upload target only where canWrite); idp-cmi still decides every write.
func (a *API) knowledgeBases(r *http.Request, p authorization.Principal) (int, any, error) {
	status, raw, err := a.cmiJSON(r, p, http.MethodGet, "/v1/knowledge/bases", nil, nil)
	if err != nil {
		return 0, nil, err
	}
	var in struct {
		KnowledgeBases []struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
			Scope       struct {
				Kind string `json:"kind"`
			} `json:"scope"`
			Source    string `json:"source"`
			Status    string `json:"status"`
			CanWrite  bool   `json:"canWrite"`
			CanManage bool   `json:"canManage"`
		} `json:"knowledgeBases"`
	}
	if b, _ := raw.(json.RawMessage); json.Unmarshal(b, &in) != nil {
		return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-cmi answered something unexpected")
	}
	out := workspace.KnowledgeBaseList{KnowledgeBases: []workspace.KnowledgeBase{}}
	for _, b := range in.KnowledgeBases {
		if !workspace.KnowledgeBaseNamePattern.MatchString(b.Name) || (b.Status != "active" && b.Status != "archived") {
			continue
		}
		name := workspace.PlainText(b.DisplayName, 120)
		if name == "" {
			name = b.Name
		}
		out.KnowledgeBases = append(out.KnowledgeBases, workspace.KnowledgeBase{
			Name: b.Name, DisplayName: name, Scope: workspace.PlainText(b.Scope.Kind, 16), Source: sourceName(b.Source),
			Status: b.Status, CanWrite: b.CanWrite, CanManage: b.CanManage})
	}
	return status, out, nil
}

// knowledgeRead reads one place of a document as idp-cmi's /v1/context/read: the member's body names only the place; the document is
// the path's, and nothing that widens the read (scope, sources) is passed.
func (a *API) knowledgeRead(r *http.Request, p authorization.Principal) (int, any, error) {
	id, err := kbPathID(r, "id")
	if err != nil {
		return 0, nil, err
	}
	raw, err := readBody(r)
	if err != nil {
		return 0, nil, err
	}
	var in struct {
		Locator json.RawMessage `json:"locator"`
	}
	if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &in) != nil {
		return 0, nil, transport.Fail(http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body")
	}
	body := map[string]any{"documentId": id, "purpose": "workspace.document-page", "budget": map[string]any{"maxTokens": 6000}}
	if l := bytes.TrimSpace(in.Locator); len(l) > 0 && string(l) != "null" {
		var loc map[string]any
		if json.Unmarshal(l, &loc) != nil || loc == nil {
			return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "the locator must be an object")
		}
		body["locator"] = loc
	}
	return a.cmiJSON(r, p, http.MethodPost, "/v1/context/read", body, nil)
}

// the limits of a report (the agreement), in characters
const (
	reportTextMax  = 2000
	reportWhereMax = 1000
)

func (a *API) knowledgeReport(r *http.Request, p authorization.Principal) (int, any, error) {
	id, err := kbPathID(r, "id")
	if err != nil {
		return 0, nil, err
	}
	var in struct {
		Where string `json:"where"`
		Text  string `json:"text"`
	}
	if err := decode(r, &in); err != nil {
		return 0, nil, err
	}
	if strings.TrimSpace(in.Text) == "" {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "say what is wrong")
	}
	if utf8.RuneCountInString(in.Text) > reportTextMax || utf8.RuneCountInString(in.Where) > reportWhereMax {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "the report is too long")
	}
	body := map[string]string{"text": in.Text}
	if in.Where != "" {
		body["where"] = in.Where
	}
	return a.cmiJSON(r, p, http.MethodPost, "/v1/knowledge/documents/"+id+"/reports", body, nil)
}

func (a *API) knowledgeResolve(r *http.Request, p authorization.Principal) (int, any, error) {
	id, err := kbPathID(r, "id")
	if err != nil {
		return 0, nil, err
	}
	var in struct {
		Note string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		return 0, nil, err
	}
	if utf8.RuneCountInString(in.Note) > reportTextMax {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "the note is too long")
	}
	return a.cmiJSON(r, p, http.MethodPost, "/v1/knowledge/reports/"+id+"/resolve", map[string]string{"note": in.Note}, nil)
}

// tooLarge reads a body at most max bytes and remembers that it was cut: the transport reports a body that failed to read as
// its own error, and the member must be told what happened, not "unreachable".
type limited struct {
	r       io.Reader
	left    int64
	tripped bool
}

func (l *limited) Read(b []byte) (int, error) {
	if l.left <= 0 {
		// one more byte tells a body of exactly max bytes from a larger one
		var one [1]byte
		n, err := l.r.Read(one[:])
		if n > 0 {
			l.tripped = true
			return 0, errBodyTooLarge
		}
		return 0, err
	}
	if int64(len(b)) > l.left {
		b = b[:l.left]
	}
	n, err := l.r.Read(b)
	l.left -= int64(n)
	return n, err
}

var errBodyTooLarge = errors.New("the body is larger than the limit")

// stream sends the request's body on to idp-cmi without holding it: a body declared over the limit is refused first, one that
// turns out to be over it is cut at the limit (idp-cmi sees a body that did not finish, never a complete one).
func (a *API) stream(w http.ResponseWriter, r *http.Request, p authorization.Principal, method, path string, header map[string]string, max int64, window time.Duration, what, hint string) (int, any, error) {
	ds, err := a.cmi()
	if err != nil {
		return 0, nil, err
	}
	if r.ContentLength > max {
		return 0, nil, transport.Fail(http.StatusRequestEntityTooLarge, "TOO_LARGE", what+" is larger than "+strconv.FormatInt(max>>20, 10)+" MiB"+hint)
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(window))
	_ = rc.SetWriteDeadline(time.Now().Add(window))
	ctx, cancel := context.WithTimeout(r.Context(), window)
	defer cancel()
	body := &limited{r: r.Body, left: max}
	hdr := map[string]string{"Accept": "application/json"}
	for k, v := range header {
		hdr[k] = v
	}
	length := r.ContentLength
	if length < 0 {
		length = -1
	}
	resp, f, err := ds.Open(ctx, p, method, path, hdr, body, length)
	if resp == nil {
		if body.tripped {
			return 0, nil, transport.Fail(http.StatusRequestEntityTooLarge, "TOO_LARGE", what+" is larger than "+strconv.FormatInt(max>>20, 10)+" MiB"+hint)
		}
		return 0, nil, unreachable(f, err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return 0, nil, systemProblem("idp-cmi", resp.StatusCode, answer)
	}
	if !json.Valid(answer) {
		return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-cmi answered something that is not JSON")
	}
	return resp.StatusCode, json.RawMessage(answer), nil
}

func (a *API) knowledgeUploadOriginal(w http.ResponseWriter, r *http.Request, p authorization.Principal) (int, any, error) {
	id, err := kbPathID(r, "id")
	if err != nil {
		return 0, nil, err
	}
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	media = strings.ToLower(strings.TrimSpace(media))
	if media == "" {
		return 0, nil, transport.Fail(http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA", "the file's media type is required")
	}
	return a.stream(w, r, p, http.MethodPut, "/v1/knowledge/documents/"+id+"/original", map[string]string{"Content-Type": media}, KnowledgeMaxOriginal, KnowledgeFileTransfer, "the file", "")
}

func (a *API) knowledgeImport(w http.ResponseWriter, r *http.Request, p authorization.Principal) (int, any, error) {
	media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	media = strings.ToLower(strings.TrimSpace(media))
	if media != "application/zip" && media != "application/x-zip-compressed" {
		return 0, nil, transport.Fail(http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA", "an import takes a zip file")
	}
	// idp-cmi sizes the buffer of an import from Content-Length: a body of unknown length costs it twice the memory, so the request is
	// sent on with the length it came with, never chunked, and one that has none is refused here
	if r.ContentLength < 0 {
		return 0, nil, transport.Fail(http.StatusLengthRequired, "LENGTH_REQUIRED", "an import needs its size: send the zip with a Content-Length")
	}
	return a.stream(w, r, p, http.MethodPost, "/v1/knowledge/imports"+kbQuery(r, kbImportQuery), map[string]string{"Content-Type": "application/zip"}, KnowledgeMaxImport, KnowledgeImportTransfer, "the zip", ": split it into several zips, or upload the folder instead")
}

// the media types an original is served as; any other is an opaque download
var servedAs = map[string]bool{
	"application/pdf": true, "text/plain": true, "text/markdown": true, "image/png": true, "image/jpeg": true, "image/tiff": true,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   true,
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": true,
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         true,
}

// knowledgeDownload streams the original as an attachment that no browser renders: Content-Disposition attachment, nosniff and a
// sandboxing CSP, set here whatever idp-cmi sent (an original is untrusted content).
func (a *API) knowledgeDownload(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	if !p.Has(authorization.RoleMember) && !p.Has(authorization.RoleAdmin) {
		transport.WriteProblem(w, transport.Fail(http.StatusForbidden, "FORBIDDEN", "role ws-member required"))
		return
	}
	fail := func(err error) { a.writeError(w, r, err) }
	ds, err := a.cmi()
	if err != nil {
		fail(err)
		return
	}
	id, err := kbPathID(r, "id")
	if err != nil {
		fail(err)
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(KnowledgeFileTransfer))
	ctx, cancel := context.WithTimeout(r.Context(), KnowledgeFileTransfer)
	defer cancel()
	resp, f, terr := ds.Open(ctx, p, http.MethodGet, "/v1/knowledge/documents/"+id+"/original", nil, nil, -1)
	if resp == nil {
		fail(unreachable(f, terr))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			fail(transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-cmi answered something unexpected"))
			return
		}
		fail(systemProblem("idp-cmi", resp.StatusCode, answer))
		return
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if !servedAs[media] {
		media = "application/octet-stream"
	}
	name := "original"
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		if n := safeFileName(params["filename"]); n != "" {
			name = n
		}
	}
	h := w.Header()
	h.Set("Content-Type", media)
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, no-store")
	if resp.ContentLength >= 0 {
		h.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, resp.Body)
}

// safeFileName is a file name for a download: plain text, no path, no control characters, at most 200 characters.
func safeFileName(s string) string {
	s = strings.NewReplacer("/", "_", "\\", "_").Replace(workspace.PlainText(s, 200))
	if s == "." || s == ".." {
		return ""
	}
	return s
}

// roleW is role for a handler that needs the response writer too (the upload sets its own read and write deadlines on it).
func (a *API) roleW(h func(http.ResponseWriter, *http.Request, authorization.Principal) (int, any, error), roles ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a.role(func(r *http.Request, p authorization.Principal) (int, any, error) { return h(w, r, p) }, roles...)(w, r)
	}
}

// sourceName is a source's name as idp-cmi spells one, or "" when it is not.
func sourceName(s string) string {
	if !workspace.KnowledgeBaseNamePattern.MatchString(s) {
		return ""
	}
	return s
}
