package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
)

// fakeCMI is idp-cmi as the agreement docs/adr/kb5-api.md ("CMI 一侧") describes it: documents with duplicate detection by the
// SHA-256 of the original, imports of zips, reports, the outline and the read of a place. It accepts exactly one credential per
// member, "Bearer <member token>" (or "exchanged:<name>" behind a token exchange), and records every call: a call with any
// other credential is refused with 401, as the real service refuses a token that is not the member's.
type fakeCMI struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	accept  map[string]string // credential -> subject
	calls   []fakeCall
	docs    map[string]map[string]any
	hashes  map[string]string // knowledge base + sha -> document id
	seq     int
	got     chan struct{} // closed when the first bytes of an upload body arrived (the streaming test)
	gotOnce sync.Once
	// uploaded is how many body bytes the last original upload delivered, and whether it ended in an error
	uploaded   int64
	uploadErr  error
	original   []byte
	originalH  map[string]string
	reportsOut []map[string]any
}

type fakeCall struct {
	Method, URI, Auth, ContentType string
	ContentLength                  int64
	TransferEncoding               []string
	Body                           []byte // JSON bodies only; an upload's body is counted, not kept
}

func newFakeCMI(t *testing.T, accept map[string]string) *fakeCMI {
	f := &fakeCMI{t: t, accept: accept, docs: map[string]map[string]any{}, hashes: map[string]string{}, got: make(chan struct{})}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCMI) downstream() *dispatch.Downstream {
	return &dispatch.Downstream{Endpoint: f.srv.URL, Auth: dispatch.AuthForward, HTTP: f.srv.Client()}
}

func (f *fakeCMI) callsTo(prefix string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if strings.HasPrefix(c.URI, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeCMI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeCMI) problem(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, code, msg)
}

func (f *fakeCMI) serve(w http.ResponseWriter, r *http.Request) {
	c := fakeCall{Method: r.Method, URI: r.URL.RequestURI(), Auth: r.Header.Get("Authorization"), ContentType: r.Header.Get("Content-Type"), ContentLength: r.ContentLength, TransferEncoding: r.TransferEncoding}
	isUpload := (r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/original")) || (r.Method == http.MethodPost && r.URL.Path == "/v1/knowledge/imports")
	f.mu.Lock()
	f.calls = append(f.calls, c) // recorded when the request arrives: a refusal before idp-cmi is asked leaves nothing here
	idx := len(f.calls) - 1
	f.mu.Unlock()
	var body []byte
	if isUpload {
		n, h, err := f.drain(r)
		f.mu.Lock()
		f.uploaded, f.uploadErr = n, err
		f.mu.Unlock()
		r.Header.Set("X-Test-Sha", h)
	} else {
		body, _ = io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls[idx].Body = body
		f.mu.Unlock()
	}
	subject, ok := f.accept[strings.TrimPrefix(c.Auth, "Bearer ")]
	if !ok || !strings.HasPrefix(c.Auth, "Bearer ") {
		f.problem(w, 401, "UNAUTHENTICATED", "bad token")
		return
	}
	_ = subject
	path := r.URL.Path
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == "GET" && path == "/v1/knowledge/bases":
		// the member route of idp-cmi (contract 1.8.0): what the caller can see, with the flags decided in SQL; the same list whoever asks
		_, _ = io.WriteString(w, `{"knowledgeBases":[
 {"name":"ops","displayName":"Ops handbook","scope":{"kind":"team"},"source":"ops-handbook","status":"active","canWrite":true,"canManage":true},
 {"name":"hr","displayName":"HR","scope":{"kind":"organization"},"source":"hr","status":"active","canWrite":false,"canManage":false},
 {"name":"all","displayName":"All staff\u202e","scope":{"kind":"tenant"},"source":"all-staff","status":"archived","canWrite":false,"canManage":true},
 {"name":"personal-bob-1a2b3c","displayName":"Bob's own","scope":{"kind":"subject"},"source":"member-notes","status":"active","canWrite":true,"canManage":false},
 {"name":"odd-status","displayName":"neither active nor archived","scope":{"kind":"team"},"source":"x","status":"deleted","canWrite":true,"canManage":true},
 {"name":"Bad Name!","displayName":"not a base name","scope":{"kind":"team"},"source":"x","status":"active","canWrite":true,"canManage":true}]}`)
	case r.Method == "GET" && path == "/v1/knowledge/documents":
		_, _ = io.WriteString(w, `{"documents":[{"documentId":"d1","title":"Rates","uri":"kb://me/rates.pdf","status":"active","version":1}]}`)
	case r.Method == "POST" && path == "/v1/knowledge/documents":
		f.mu.Lock()
		f.seq++
		id := fmt.Sprintf("doc-%d", f.seq)
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		in["documentId"], in["status"], in["version"] = id, "pending", 1
		f.docs[id] = in
		f.mu.Unlock()
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(in)
	case r.Method == "PUT" && strings.HasSuffix(path, "/original"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/knowledge/documents/"), "/original")
		f.mu.Lock()
		d := f.docs[id]
		sha := r.Header.Get("X-Test-Sha")
		var dup string
		if d != nil {
			key := fmt.Sprint(d["knowledgeBase"], "/", sha)
			if prev, ok := f.hashes[key]; ok && prev != id {
				dup = prev
			} else {
				f.hashes[key] = id
			}
		}
		f.mu.Unlock()
		if d == nil {
			f.problem(w, 404, "NOT_FOUND", "no such document")
			return
		}
		if dup != "" {
			_, _ = fmt.Fprintf(w, `{"duplicateOf":{"documentId":%q,"uri":%q}}`, dup, fmt.Sprint(f.docs[dup]["uri"]))
			return
		}
		_, _ = fmt.Fprintf(w, `{"documentId":%q,"status":"pending","original":{"sha256":%q}}`, id, sha)
	case r.Method == "GET" && strings.HasSuffix(path, "/original"):
		f.mu.Lock()
		h, data := f.originalH, f.original
		f.mu.Unlock()
		if data == nil {
			f.problem(w, 404, "NOT_FOUND", "no such document")
			return
		}
		for k, v := range h {
			w.Header().Set(k, v)
		}
		_, _ = w.Write(data)
	case r.Method == "GET" && strings.HasSuffix(path, "/outline"):
		_, _ = io.WriteString(w, `{"outline":[{"locator":{"page":1},"label":"第 1 页","chunkCount":2},{"locator":{"headings":["总则"]},"label":"总则","chunkCount":3}]}`)
	case r.Method == "POST" && path == "/v1/context/read":
		_, _ = io.WriteString(w, `{"packageId":"p1","digest":"x","package":{"items":[{"kind":"knowledge","id":"d1","ref":"kb://me/rates.pdf#p1","excerpt":"运价表：<b>每公斤 3 元</b>","title":"Rates"}]}}`)
	case r.Method == "POST" && strings.HasSuffix(path, "/ingest"):
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"documentId":"d1","status":"pending","ingest":{"state":"queued"}}`)
	case r.Method == "DELETE" && strings.HasPrefix(path, "/v1/knowledge/documents/"):
		_, _ = io.WriteString(w, `{"documentId":"d1","status":"revoked"}`)
	case r.Method == "GET" && strings.HasPrefix(path, "/v1/knowledge/documents/"):
		_, _ = io.WriteString(w, `{"documentId":"d1","title":"Rates","uri":"kb://me/rates.pdf","status":"active","aliases":["kb://me/copy.pdf"]}`)
	case r.Method == "POST" && path == "/v1/knowledge/imports":
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"importId":"imp-1"}`)
	case r.Method == "GET" && strings.HasPrefix(path, "/v1/knowledge/imports/"):
		// 250 entries in pages as idp-cmi pages them: `after` is the position of the first entry, `limit` the page (default 100), `next` the position of the next
		// page and absent on the last; a bad value is a 422
		after, limit := 0, 100
		if x := r.URL.Query().Get("after"); x != "" {
			n, err := strconv.Atoi(x)
			if err != nil || n < 0 {
				f.problem(w, 422, "INVALID", "after is the cursor a page gave (next)")
				return
			}
			after = n
		}
		if x := r.URL.Query().Get("limit"); x != "" {
			n, err := strconv.Atoi(x)
			if err != nil || n < 0 {
				f.problem(w, 422, "INVALID", "limit is a number of entries")
				return
			}
			limit = min(n, 1000)
		}
		const total = 250
		end := min(after+limit, total)
		var entries []string
		for i := after; i < end; i++ {
			entries = append(entries, fmt.Sprintf(`{"path":"f%d.pdf","uri":"kb://me/f%d.pdf","documentId":"d%d"}`, i, i, i))
		}
		next := ""
		if end < total {
			next = fmt.Sprintf(`,"next":"%d"`, end)
		}
		_, _ = fmt.Fprintf(w, `{"importId":"imp-1","status":"done","entries":[%s],"counts":{"total":%d}%s}`, strings.Join(entries, ","), total, next)
	case r.Method == "POST" && strings.HasSuffix(path, "/reports"):
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"reportId":"r1"}`)
	case r.Method == "GET" && path == "/v1/knowledge/reports":
		_, _ = io.WriteString(w, `{"reports":[{"reportId":"r1","documentId":"d1","uri":"kb://me/rates.pdf","title":"Rates","text":"wrong","reportedBy":"bob","reportedAt":"2026-12-02T08:00:00Z","status":"open"}]}`)
	case r.Method == "POST" && strings.HasPrefix(path, "/v1/knowledge/reports/") && strings.HasSuffix(path, "/resolve"):
		_, _ = io.WriteString(w, `{"reportId":"r1","status":"resolved"}`)
	default:
		f.problem(w, 404, "NOT_FOUND", "no such route")
	}
}

// drain reads an upload body completely, counting and hashing it, so that what the member sent can be compared with what idp-cmi got.
func (f *fakeCMI) drain(r *http.Request) (int64, string, error) {
	h := sha256.New()
	buf := make([]byte, 32<<10)
	var n int64
	for {
		m, err := r.Body.Read(buf)
		if m > 0 {
			f.gotOnce.Do(func() { close(f.got) })
			n += int64(m)
			h.Write(buf[:m])
		}
		if err == io.EOF {
			return n, hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return n, "", err
		}
	}
}

// memberVerifier authenticates "<name>-token" as the member <name> and keeps the token on the principal, as the real verifier does.
type memberVerifier struct{}

func (memberVerifier) Verify(_ context.Context, token string) (authorization.Principal, error) {
	name := strings.TrimSuffix(token, "-token")
	if name == token || name == "" {
		return authorization.Principal{}, fmt.Errorf("bad token")
	}
	roles := []string{authorization.RoleMember}
	if name == "hrlead" {
		roles = append(roles, "hr-lead")
	}
	if name == "root" {
		roles = append(roles, "cmi-admin")
	}
	return authorization.Principal{Subject: name, Tenant: "t", Roles: roles, Token: token, Method: "jwt"}, nil
}

// stubNoToken authenticates a member whose token cannot be forwarded (no bearer kept on the principal).
type stubNoToken struct{}

func (stubNoToken) Verify(_ context.Context, _ string) (authorization.Principal, error) {
	return authorization.Principal{Subject: "bob", Tenant: "t", Roles: []string{authorization.RoleMember}}, nil
}
