package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"idp-workspace/internal/dispatch"
)

// The knowledge routes (ADR-0001 D35; agreement docs/adr/kb5-api.md): what reaches idp-cmi, with whose credential, how an upload
// travels, what a download carries, and how a refusal is told. All against a fake idp-cmi that follows the agreement.

func kbServer(t *testing.T, cmi *dispatch.Downstream) *httptest.Server {
	t.Helper()
	a := &API{Auth: memberVerifier{}, CMI: cmi, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func kbCall(t *testing.T, srv *httptest.Server, method, path, token string, body io.Reader, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func problemOf(t *testing.T, raw []byte) (code, msg string) {
	t.Helper()
	var e struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("not a problem document: %q", raw)
	}
	return e.Error.Code, e.Error.Message
}

// every route of the group, with a body where it takes one: the credential test walks them all
var kbRoutes = []struct{ method, path, ctype, body string }{
	{"GET", "/v1/knowledge/bases", "", ""},
	{"GET", "/v1/knowledge/documents?knowledgeBase=me", "", ""},
	{"POST", "/v1/knowledge/documents", "application/json", `{"uri":"kb://me/a.pdf","title":"a","source":"x","text":"placeholder","awaitsOriginal":true}`},
	{"GET", "/v1/knowledge/documents/d1", "", ""},
	{"DELETE", "/v1/knowledge/documents/d1?reason=old", "", ""},
	{"PUT", "/v1/knowledge/documents/doc-1/original", "application/pdf", "%PDF-1.4 hello"},
	{"GET", "/v1/knowledge/documents/d1/original", "", ""},
	{"POST", "/v1/knowledge/documents/d1/ingest", "", ""},
	{"GET", "/v1/knowledge/documents/d1/outline", "", ""},
	{"POST", "/v1/knowledge/documents/d1/read", "application/json", `{"locator":{"page":1}}`},
	{"POST", "/v1/knowledge/documents/d1/reports", "application/json", `{"where":"p.1","text":"wrong"}`},
	{"POST", "/v1/knowledge/imports?knowledgeBase=me", "application/zip", "PK\x03\x04"},
	{"GET", "/v1/knowledge/imports/imp-1", "", ""},
	{"GET", "/v1/knowledge/reports?status=open&assignedToMe=true", "", ""},
	{"POST", "/v1/knowledge/reports/r1/resolve", "application/json", `{"note":"fixed"}`},
}

func TestKnowledgeCallsCarryTheMembersOwnToken(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.docs["doc-1"] = map[string]any{"uri": "kb://me/a.pdf", "knowledgeBase": "me"}
	f.original = []byte("bytes")
	srv := kbServer(t, f.downstream())
	for _, rt := range kbRoutes {
		var hdr map[string]string
		if rt.ctype != "" {
			hdr = map[string]string{"Content-Type": rt.ctype}
		}
		resp, raw := kbCall(t, srv, rt.method, rt.path, "bob-token", strings.NewReader(rt.body), hdr)
		if resp.StatusCode >= 300 {
			t.Errorf("%s %s: %d %s", rt.method, rt.path, resp.StatusCode, raw)
		}
	}
	for _, c := range f.calls {
		if c.Auth != "Bearer bob-token" {
			t.Errorf("%s %s reached idp-cmi with %q: the member's own token and nothing else", c.Method, c.URI, c.Auth)
		}
	}
	if len(f.calls) < len(kbRoutes) {
		t.Errorf("%d calls for %d routes", len(f.calls), len(kbRoutes))
	}
}

func TestKnowledgeBehindATokenExchangeCallsWithTheExchangedToken(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"exchanged:bob": "bob"})
	var audience string
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		audience = r.PostForm.Get("audience")
		who := strings.TrimSuffix(r.PostForm.Get("subject_token"), "-token")
		_, _ = fmt.Fprintf(w, `{"access_token":"exchanged:%s","expires_in":300}`, who)
	}))
	t.Cleanup(sts.Close)
	ds := f.downstream()
	ds.Auth = dispatch.AuthExchange
	ds.Exchange = &dispatch.Exchanger{TokenURL: sts.URL, ClientID: "ws", ClientSecret: func() (string, error) { return "s", nil }, Audience: "idp-cmi", HTTP: sts.Client()}
	srv := kbServer(t, ds)
	resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/documents", "bob-token", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if audience != "idp-cmi" || f.calls[0].Auth != "Bearer exchanged:bob" {
		t.Fatalf("audience %q, credential %q", audience, f.calls[0].Auth)
	}
}

func TestKnowledgeNeedsASignedInMemberAndAConfiguredCMI(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	resp, _ := kbCall(t, srv, "GET", "/v1/knowledge/documents", "", nil, nil)
	if resp.StatusCode != 401 || f.count() != 0 {
		t.Fatalf("%d, %d calls", resp.StatusCode, f.count())
	}
	// without a CMI target the group is not there, as "my memory" is not
	off := kbServer(t, nil)
	resp, raw := kbCall(t, off, "GET", "/v1/knowledge/documents", "bob-token", nil, nil)
	if code, _ := problemOf(t, raw); resp.StatusCode != 404 || code != "NOT_CONFIGURED" {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
}

func TestKnowledgeWithoutATokenToForwardCallsNothing(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"": "nobody"})
	a := &API{Auth: stubNoToken{}, CMI: f.downstream(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/documents", "bob-token", nil, nil)
	if code, _ := problemOf(t, raw); resp.StatusCode != 502 || code != "TARGET_UNAVAILABLE" || f.count() != 0 {
		t.Fatalf("%d %s, %d calls", resp.StatusCode, raw, f.count())
	}
}

func TestKnowledgeForwardsOnlyTheQueryItKnows(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	q := url.Values{"knowledgeBase": {"ops"}, "status": {"active"}, "docType": {"policy"}, "owner": {"me"}, "reviewOverdue": {"true"}, "limit": {"50"},
		"subject": {"alice"}, "scope": {"x"}, "debug": {"1"}}
	kbCall(t, srv, "GET", "/v1/knowledge/documents?"+q.Encode(), "bob-token", nil, nil)
	kbCall(t, srv, "GET", "/v1/knowledge/documents/d1?subject=alice", "bob-token", nil, nil)
	kbCall(t, srv, "GET", "/v1/knowledge/documents/d1/original?subject=alice", "bob-token", nil, nil)
	kbCall(t, srv, "GET", "/v1/knowledge/reports?status=open&assignedToMe=true&subject=alice&knowledgeBase=ops", "bob-token", nil, nil)
	list := f.callsTo("/v1/knowledge/documents?")
	if len(list) != 1 {
		t.Fatalf("%v", f.calls)
	}
	got, _ := url.ParseQuery(strings.SplitN(list[0].URI, "?", 2)[1])
	if got.Get("knowledgeBase") != "ops" || got.Get("status") != "active" || got.Get("docType") != "policy" || got.Get("owner") != "me" || got.Get("reviewOverdue") != "true" || got.Get("limit") != "50" {
		t.Fatalf("the filters did not arrive: %v", got)
	}
	for _, c := range f.calls {
		if strings.Contains(c.URI, "subject") || strings.Contains(c.URI, "debug") || strings.Contains(c.URI, "scope=") {
			t.Errorf("%s: naming another member (or anything unknown) is not the workspace's to forward", c.URI)
		}
	}
	if r := f.callsTo("/v1/knowledge/reports"); len(r) != 1 || !strings.Contains(r[0].URI, "assignedToMe=true") || !strings.Contains(r[0].URI, "knowledgeBase=ops") {
		t.Fatalf("%v", r)
	}
}

func TestKnowledgeIDsThatAreNotIDsNeverReachIdpCMI(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	for _, id := range []string{"..%2F..%2Fapi%2Fv1%2Fpolicy", "a%20b", "%2e%2e", strings.Repeat("a", 129), "d1%3Fx%3D1"} {
		for _, p := range []string{"/v1/knowledge/documents/%s", "/v1/knowledge/documents/%s/original", "/v1/knowledge/documents/%s/outline", "/v1/knowledge/imports/%s"} {
			resp, _ := kbCall(t, srv, "GET", fmt.Sprintf(p, id), "bob-token", nil, nil)
			if resp.StatusCode != 404 {
				t.Errorf(p+" %s: %d", id, resp.StatusCode)
			}
		}
	}
	if f.count() != 0 {
		t.Fatalf("idp-cmi was called: %v", f.calls)
	}
}

// ---- the upload ----

func TestKnowledgeUploadStreamsToIdpCMIWhileTheMemberIsStillSending(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.docs["doc-1"] = map[string]any{"uri": "kb://me/a.pdf", "knowledgeBase": "me"}
	srv := kbServer(t, f.downstream())
	pr, pw := io.Pipe()
	done := make(chan *http.Response, 1)
	go func() {
		req, _ := http.NewRequest("PUT", srv.URL+"/v1/knowledge/documents/doc-1/original", pr) // no length: chunked
		req.Header.Set("Authorization", "Bearer bob-token")
		req.Header.Set("Content-Type", "application/pdf")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			done <- nil
			return
		}
		done <- resp
	}()
	t.Cleanup(func() { pw.CloseWithError(io.ErrClosedPipe) }) // a failed check must not leave the double waiting for the rest of the body (the server's Close would hang)
	first := bytes.Repeat([]byte("a"), 64<<10)
	if _, err := pw.Write(first); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.got: // idp-cmi has bytes while the member has not finished: nothing is held back until the end
	case <-time.After(5 * time.Second):
		t.Fatal("the first bytes did not reach idp-cmi before the member finished sending: the upload is buffered")
	}
	_, _ = pw.Write(first)
	_ = pw.Close()
	resp := <-done
	if resp == nil || resp.StatusCode != 200 {
		t.Fatalf("%v", resp)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.uploaded != int64(2*len(first)) {
		t.Fatalf("idp-cmi received %d bytes", f.uploaded)
	}
}

func TestKnowledgeUploadPassesTheMediaTypeAndLengthOn(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.docs["doc-1"] = map[string]any{"uri": "kb://me/a.pdf", "knowledgeBase": "me"}
	srv := kbServer(t, f.downstream())
	kbCall(t, srv, "PUT", "/v1/knowledge/documents/doc-1/original", "bob-token", strings.NewReader("%PDF-1.4 0123456789"), map[string]string{"Content-Type": "application/pdf"})
	c := f.callsTo("/v1/knowledge/documents/doc-1/original")[0]
	if c.ContentType != "application/pdf" || c.ContentLength != 19 {
		t.Fatalf("%+v", c)
	}
}

func TestKnowledgeUploadOverTheLimitIsRefusedBeforeIdpCMIHearsOfIt(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.docs["doc-1"] = map[string]any{"uri": "kb://me/a.pdf", "knowledgeBase": "me"}
	srv := kbServer(t, f.downstream())
	// declared: refused at once, nothing read
	req, _ := http.NewRequest("PUT", srv.URL+"/v1/knowledge/documents/doc-1/original", io.LimitReader(zeros{}, 51<<20))
	req.ContentLength = 51 << 20
	req.Header.Set("Authorization", "Bearer bob-token")
	req.Header.Set("Content-Type", "application/pdf")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if code, _ := problemOf(t, raw); resp.StatusCode != 413 || code != "TOO_LARGE" {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if f.count() != 0 {
		t.Fatalf("idp-cmi was called for a body declared too large: %v", f.calls)
	}
	// not declared (chunked): cut at the limit; idp-cmi never gets more than 50 MiB and learns the upload did not finish
	req, _ = http.NewRequest("PUT", srv.URL+"/v1/knowledge/documents/doc-1/original", io.NopCloser(io.LimitReader(zeros{}, 51<<20)))
	req.Header.Set("Authorization", "Bearer bob-token")
	req.Header.Set("Content-Type", "application/pdf")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if code, _ := problemOf(t, raw); resp.StatusCode != 413 || code != "TOO_LARGE" {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	for i := 0; i < 200; i++ { // idp-cmi finishes reading after the workspace has answered
		f.mu.Lock()
		done := f.uploadErr != nil
		f.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.uploaded > 50<<20 || f.uploadErr == nil {
		t.Fatalf("idp-cmi received %d bytes, err %v: it must not see a body over the limit as a complete one", f.uploaded, f.uploadErr)
	}
}

func TestKnowledgeUploadOfExactlyTheLimitPasses(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.docs["doc-1"] = map[string]any{"uri": "kb://me/a.pdf", "knowledgeBase": "me"}
	srv := kbServer(t, f.downstream())
	req, _ := http.NewRequest("PUT", srv.URL+"/v1/knowledge/documents/doc-1/original", io.LimitReader(zeros{}, 50<<20))
	req.ContentLength = 50 << 20
	req.Header.Set("Authorization", "Bearer bob-token")
	req.Header.Set("Content-Type", "application/pdf")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if resp.StatusCode != 200 || f.uploaded != 50<<20 {
		t.Fatalf("%d, %d bytes", resp.StatusCode, f.uploaded)
	}
}

func TestKnowledgeUploadTellsAnOriginalThatIsAlreadyThere(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.docs["doc-1"] = map[string]any{"uri": "kb://me/a.pdf", "knowledgeBase": "me"}
	f.docs["doc-2"] = map[string]any{"uri": "kb://me/b.pdf", "knowledgeBase": "me"}
	srv := kbServer(t, f.downstream())
	put := func(id string) map[string]any {
		resp, raw := kbCall(t, srv, "PUT", "/v1/knowledge/documents/"+id+"/original", "bob-token", strings.NewReader("%PDF same bytes"), map[string]string{"Content-Type": "application/pdf"})
		var out map[string]any
		if resp.StatusCode != 200 || json.Unmarshal(raw, &out) != nil {
			t.Fatalf("%d %s", resp.StatusCode, raw)
		}
		return out
	}
	if put("doc-1")["duplicateOf"] != nil {
		t.Fatal("the first is not a duplicate")
	}
	dup, _ := put("doc-2")["duplicateOf"].(map[string]any)
	if dup["documentId"] != "doc-1" || dup["uri"] != "kb://me/a.pdf" {
		t.Fatalf("the answer of idp-cmi did not pass through: %v", dup)
	}
}

func TestKnowledgeImportStreamsAZipWithItsQuery(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	q := url.Values{"knowledgeBase": {"ops"}, "pathPrefix": {"2026/q4"}, "docType": {"policy"}, "validFrom": {"2026-12-01T00:00:00Z"}, "owner": {"bob"},
		"reviewDue": {"2027-06-01T00:00:00Z"}, "entities": {`[{"type":"customer","id":"C1"}]`}, "sensitivity": {"internal"}, "evil": {"1"}}
	resp, raw := kbCall(t, srv, "POST", "/v1/knowledge/imports?"+q.Encode(), "bob-token", strings.NewReader("PK\x03\x04 zip"), map[string]string{"Content-Type": "application/zip"})
	if resp.StatusCode != 202 || !strings.Contains(string(raw), "imp-1") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	c := f.callsTo("/v1/knowledge/imports")[0]
	got, _ := url.ParseQuery(strings.SplitN(c.URI, "?", 2)[1])
	for _, k := range []string{"knowledgeBase", "pathPrefix", "docType", "validFrom", "owner", "reviewDue", "entities", "sensitivity"} {
		if got.Get(k) != q.Get(k) {
			t.Errorf("%s: %q", k, got.Get(k))
		}
	}
	if got.Has("evil") || c.ContentType != "application/zip" || f.uploaded != 8 {
		t.Fatalf("%+v %v %d", c, got, f.uploaded)
	}
	// a body that is not a zip by its media type is the member's mistake, said before idp-cmi is asked
	n := f.count()
	resp, raw = kbCall(t, srv, "POST", "/v1/knowledge/imports", "bob-token", strings.NewReader("x"), map[string]string{"Content-Type": "text/html"})
	if code, _ := problemOf(t, raw); resp.StatusCode != 415 || code != "UNSUPPORTED_MEDIA" || f.count() != n {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// ---- the download ----

func TestKnowledgeDownloadIsAlwaysAnAttachmentThatIsNeverRendered(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.original = []byte("<html><script>alert(1)</script></html>")
	// what a careless or hostile idp-cmi (or a bug in it) might send: the workspace sets its own headers
	f.originalH = map[string]string{"Content-Type": "text/html", "Content-Disposition": "inline", "Set-Cookie": "sid=1", "Content-Security-Policy": "default-src *"}
	srv := kbServer(t, f.downstream())
	resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/documents/d1/original", "bob-token", nil, nil)
	if resp.StatusCode != 200 || string(raw) != string(f.original) {
		t.Fatalf("%d %q", resp.StatusCode, raw)
	}
	h := resp.Header
	if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || strings.Contains(h.Get("Content-Security-Policy"), "*") {
		t.Fatalf("%v", h)
	}
	if h.Get("Set-Cookie") != "" || h.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("%v", h)
	}
	if strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		t.Fatalf("an original is never served as a page: %q", h.Get("Content-Type"))
	}
}

func TestKnowledgeDownloadKeepsAFileNameButNotItsInjection(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.original = []byte("x")
	f.originalH = map[string]string{"Content-Type": "application/pdf", "Content-Disposition": `attachment; filename="运价表 \"v2\"\r\nX-Evil: 1.pdf"`}
	srv := kbServer(t, f.downstream())
	resp, _ := kbCall(t, srv, "GET", "/v1/knowledge/documents/d1/original", "bob-token", nil, nil)
	d := resp.Header.Get("Content-Disposition")
	if !strings.HasPrefix(d, "attachment") || resp.Header.Get("X-Evil") != "" || strings.ContainsAny(d, "\r\n") || !strings.Contains(d, "filename") {
		t.Fatalf("%q %v", d, resp.Header)
	}
	if resp.Header.Get("Content-Type") != "application/pdf" {
		t.Fatalf("%q", resp.Header.Get("Content-Type"))
	}
}

func TestKnowledgeDownloadOfADocumentTheMemberCannotSeeIsA404(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream()) // the fake has no original: its 404
	resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/documents/d1/original", "bob-token", nil, nil)
	code, _ := problemOf(t, raw)
	if resp.StatusCode != 404 || code != "NOT_FOUND" || resp.Header.Get("Content-Disposition") != "" {
		t.Fatalf("%d %s %v", resp.StatusCode, raw, resp.Header)
	}
}

// ---- errors ----

func TestKnowledgeTellsIdpCMIsRefusalsWithoutItsInternals(t *testing.T) {
	cases := []struct {
		status        int
		answer        string
		want          int
		code, message string
	}{
		{404, `{"error":{"code":"NOT_FOUND","message":"no such document"}}`, 404, "NOT_FOUND", "no such document"},
		{403, `{"error":{"code":"FORBIDDEN","message":"not a manager of this base"}}`, 403, "FORBIDDEN", "not a manager"},
		{409, `{"error":{"code":"CONFLICT","message":"a conversion is queued"}}`, 409, "CONFLICT", "a conversion is queued"},
		{422, `{"error":{"code":"INVALID","message":"uri must be kb://ops/... see http://10.1.2.3:8095/docs"}}`, 422, "INVALID", "uri must be"},
		{429, `{"error":{"code":"RATE_LIMITED","message":"slow down"}}`, 429, "RATE_LIMITED", "slow down"},
		{401, `{"error":{"code":"UNAUTHENTICATED","message":"token for aud x"}}`, 403, "FORBIDDEN", "credential"},
		{500, `{"error":{"code":"INTERNAL","message":"pq: relation knowledge_documents missing at /srv/cmi/store.go:88"}}`, 502, "TARGET_UNAVAILABLE", "failed (500)"},
		{503, `<html>nginx at 10.1.2.3</html>`, 502, "TARGET_UNAVAILABLE", "failed (503)"},
		{418, `not json`, 418, "HTTP_418", "refused"},
		{400, `{"error":{"code":"<img src=x onerror=alert(1)>","message":"bad"}}`, 400, "HTTP_400", "bad"}, // a code that is not a code is not passed on
	}
	for _, c := range cases {
		ds := hostDouble(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.answer)
		})
		srv := kbServer(t, ds)
		for _, rt := range []struct{ m, p string }{{"GET", "/v1/knowledge/documents/d1"}, {"GET", "/v1/knowledge/documents/d1/original"}, {"POST", "/v1/knowledge/documents/d1/ingest"}} {
			resp, raw := kbCall(t, srv, rt.m, rt.p, "bob-token", nil, nil)
			code, msg := problemOf(t, raw)
			if resp.StatusCode != c.want || code != c.code || !strings.Contains(msg, c.message) {
				t.Errorf("%d %s: %d %s %q", c.status, rt.p, resp.StatusCode, code, msg)
			}
			for _, leak := range []string{ds.Endpoint, "10.1.2.3", "knowledge_documents", "store.go", "aud x", "http://"} {
				if strings.Contains(string(raw), leak) {
					t.Errorf("%d %s: %q leaked in %s", c.status, rt.p, leak, raw)
				}
			}
		}
	}
}

func TestKnowledgeWhenIdpCMIIsUnreachable(t *testing.T) {
	ds := &dispatch.Downstream{Endpoint: "http://127.0.0.1:9", Auth: dispatch.AuthForward}
	srv := kbServer(t, ds)
	resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/documents", "bob-token", nil, nil)
	code, msg := problemOf(t, raw)
	if resp.StatusCode != 502 || code != "TARGET_UNAVAILABLE" || strings.Contains(msg, "127.0.0.1") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
}

// ---- the other routes ----

func TestKnowledgeReadOfAPlaceAsksIdpCMIForExactlyThatPlace(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	resp, raw := kbCall(t, srv, "POST", "/v1/knowledge/documents/d1/read", "bob-token", strings.NewReader(`{"locator":{"page":3},"documentId":"other","scope":{"kind":"subject","id":"alice"},"sources":["x"]}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 || !strings.Contains(string(raw), "每公斤") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	var sent map[string]any
	_ = json.Unmarshal(f.callsTo("/v1/context/read")[0].Body, &sent)
	if sent["documentId"] != "d1" || sent["scope"] != nil || sent["sources"] != nil {
		t.Fatalf("the member's body decided more than the place: %v", sent)
	}
	if loc, _ := sent["locator"].(map[string]any); loc["page"] != float64(3) || sent["purpose"] == "" {
		t.Fatalf("%v", sent)
	}
	// a locator that is not an object is refused here
	resp, _ = kbCall(t, srv, "POST", "/v1/knowledge/documents/d1/read", "bob-token", strings.NewReader(`{"locator":"page 3"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 400 && resp.StatusCode != 422 {
		t.Fatalf("%d", resp.StatusCode)
	}
}

func TestKnowledgeReportReachesIdpCMIWithJustTheTwoFields(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	resp, raw := kbCall(t, srv, "POST", "/v1/knowledge/documents/d1/reports", "bob-token", strings.NewReader(`{"where":"第 3 页","text":"数字不对","reportedBy":"alice","status":"resolved"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 400 {
		t.Fatalf("an unknown field is refused: %d %s", resp.StatusCode, raw)
	}
	resp, raw = kbCall(t, srv, "POST", "/v1/knowledge/documents/d1/reports", "bob-token", strings.NewReader(`{"where":"第 3 页","text":"数字不对"}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 201 || !strings.Contains(string(raw), "r1") {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	var sent map[string]any
	_ = json.Unmarshal(f.callsTo("/v1/knowledge/documents/d1/reports")[0].Body, &sent)
	if len(sent) != 2 || sent["where"] != "第 3 页" || sent["text"] != "数字不对" {
		t.Fatalf("%v", sent)
	}
	// the limits of the agreement are checked here too: text 2000, where 1000 characters, text not empty
	for _, body := range []string{`{"text":""}`, `{"text":"` + strings.Repeat("字", 2001) + `"}`, `{"where":"` + strings.Repeat("字", 1001) + `","text":"x"}`} {
		n := f.count()
		resp, _ = kbCall(t, srv, "POST", "/v1/knowledge/documents/d1/reports", "bob-token", strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
		if resp.StatusCode != 422 || f.count() != n {
			t.Errorf("%.30s: %d", body, resp.StatusCode)
		}
	}
}

func TestKnowledgeBasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob", "hrlead-token": "hrlead", "root-token": "root"})
	srv := kbServer(t, f.downstream())
	type base struct {
		Name, DisplayName, Scope, Source, Status string
		CanWrite, CanManage                      bool
	}
	get := func(token string) []base {
		resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/bases", token, nil, nil)
		var out struct {
			KnowledgeBases []base `json:"knowledgeBases"`
		}
		if resp.StatusCode != 200 || json.Unmarshal(raw, &out) != nil {
			t.Fatalf("%d %s", resp.StatusCode, raw)
		}
		return out.KnowledgeBases
	}
	want := []base{
		{"ops", "Ops handbook", "team", "ops-handbook", "active", true, true},
		{"hr", "HR", "organization", "hr", "active", false, false},
		{"all", "All staff", "tenant", "all-staff", "archived", false, true}, // the bidirectional override is gone from the display name
		{"personal-bob-1a2b3c", "Bob's own", "subject", "member-notes", "active", true, false},
	}
	// the flags are idp-cmi's, whoever asks: a role the token holds (a CMI administrator's, a manager's) changes nothing in the workspace
	for _, token := range []string{"bob-token", "hrlead-token", "root-token"} {
		got := get(token)
		if len(got) != len(want) {
			t.Fatalf("%s: %+v", token, got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: %+v, want %+v", token, got[i], want[i])
			}
		}
	}
	for _, c := range f.calls {
		if c.URI != "/v1/knowledge/bases" {
			t.Errorf("%s: the member's route of idp-cmi is the only one asked, not the administrators'", c.URI)
		}
	}
}

func TestKnowledgeBasesWhenIdpCMIAnswersSomethingElse(t *testing.T) {
	ds := hostDouble(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"knowledgeBases":[{"name":"ops","displayName":"Ops","scope":{"kind":"team"},"source":"ops","status":"active","canWrite":"yes","canManage":true}]}`)
	})
	srv := kbServer(t, ds)
	resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/bases", "bob-token", nil, nil)
	if code, _ := problemOf(t, raw); resp.StatusCode != 502 || code != "TARGET_UNAVAILABLE" {
		t.Fatalf("a flag that is not a boolean is not guessed at: %d %s", resp.StatusCode, raw)
	}
}

// What the workspace relies on for who may do what: its routes ask for the ws-member role and nothing about managing a base (hiding
// "知识库管理" is the page's convenience); idp-cmi decides every write and every resolve, and its refusal reaches the page as it is.
func TestKnowledgeAMemberWhoIsNoManagerIsRefusedByIdpCMIAndTheRefusalReachesThePage(t *testing.T) {
	ds := hostDouble(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `{"error":{"code":"FORBIDDEN","message":"not a manager of knowledge base ops"}}`)
	})
	srv := kbServer(t, ds)
	for _, rt := range []struct{ m, p, body, ctype string }{
		{"POST", "/v1/knowledge/documents", `{"uri":"kb://ops/a.pdf","title":"a","source":"ops-handbook","text":"placeholder","awaitsOriginal":true,"knowledgeBase":"ops"}`, "application/json"},
		{"PUT", "/v1/knowledge/documents/d1/original", "%PDF", "application/pdf"},
		{"POST", "/v1/knowledge/imports?knowledgeBase=ops", "PK\x03\x04", "application/zip"},
		{"POST", "/v1/knowledge/reports/r1/resolve", `{"note":"x"}`, "application/json"},
		{"POST", "/v1/knowledge/documents/d1/ingest", "", ""},
		{"DELETE", "/v1/knowledge/documents/d1", "", ""},
	} {
		resp, raw := kbCall(t, srv, rt.m, rt.p, "bob-token", strings.NewReader(rt.body), map[string]string{"Content-Type": rt.ctype})
		if code, _ := problemOf(t, raw); resp.StatusCode != 403 || code != "FORBIDDEN" {
			t.Errorf("%s %s: %d %s", rt.m, rt.p, resp.StatusCode, raw)
		}
	}
}

func TestKnowledgeUploadWithoutAMediaTypeIsRefusedBeforeIdpCMIIsAsked(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	resp, raw := kbCall(t, srv, "PUT", "/v1/knowledge/documents/doc-1/original", "bob-token", strings.NewReader("data"), nil)
	if code, _ := problemOf(t, raw); resp.StatusCode != 415 || code != "UNSUPPORTED_MEDIA" || f.count() != 0 {
		t.Fatalf("%d %s, %d calls", resp.StatusCode, raw, f.count())
	}
}

func TestKnowledgeImportOverTheZipLimitIsRefusedBeforeIdpCMIHearsOfIt(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	req, _ := http.NewRequest("POST", srv.URL+"/v1/knowledge/imports?knowledgeBase=me", io.LimitReader(zeros{}, 128<<20+1))
	req.ContentLength = 128<<20 + 1 // idp-cmi's own limit for a zip is 128 MiB: one byte more is refused here
	req.Header.Set("Authorization", "Bearer bob-token")
	req.Header.Set("Content-Type", "application/zip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	code, msg := problemOf(t, raw)
	if resp.StatusCode != 413 || code != "TOO_LARGE" || !strings.Contains(msg, "128 MiB") || !strings.Contains(msg, "several zips") || f.count() != 0 {
		t.Fatalf("%d %s, %d calls", resp.StatusCode, raw, f.count())
	}
}

func TestKnowledgeImportOfExactlyTheZipLimitPasses(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	req, _ := http.NewRequest("POST", srv.URL+"/v1/knowledge/imports?knowledgeBase=me", io.LimitReader(zeros{}, 128<<20))
	req.ContentLength = 128 << 20
	req.Header.Set("Authorization", "Bearer bob-token")
	req.Header.Set("Content-Type", "application/zip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if resp.StatusCode != 202 || f.uploaded != 128<<20 {
		t.Fatalf("%d, %d bytes", resp.StatusCode, f.uploaded)
	}
}

func TestKnowledgeDownloadNameCannotClimbOrReorder(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.original = []byte("x")
	f.originalH = map[string]string{"Content-Type": "application/pdf", "Content-Disposition": `attachment; filename="../../etc/pa` + "\u202e" + `ss\\x.pdf"`}
	srv := kbServer(t, f.downstream())
	resp, _ := kbCall(t, srv, "GET", "/v1/knowledge/documents/d1/original", "bob-token", nil, nil)
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || params["filename"] == "" || strings.ContainsAny(params["filename"], "/\\\u202e") {
		t.Fatalf("%q %v: a downloaded file's name is not a path and has no bidirectional override", resp.Header.Get("Content-Disposition"), err)
	}
}

// idp-cmi lets a file take 10 minutes (an import gets its own, shorter limit there): the workspace does not wait longer than idp-cmi does.
func TestKnowledgeTransferWindowsDoNotOutlastIdpCMIs(t *testing.T) {
	if KnowledgeFileTransfer != 10*time.Minute {
		t.Fatalf("a file's window is %v", KnowledgeFileTransfer)
	}
	if KnowledgeImportTransfer <= 0 || KnowledgeImportTransfer >= KnowledgeFileTransfer {
		t.Fatalf("an import's window %v must be shorter than a file's %v", KnowledgeImportTransfer, KnowledgeFileTransfer)
	}
}

// idp-cmi sizes the buffer of an import from Content-Length (a body of unknown length costs it twice the memory): the request the workspace sends
// carries the length the member's request had, and is never chunked; a request without a length is refused here, before idp-cmi is asked.
func TestKnowledgeImportGoesToIdpCMIWithItsLengthAndNeverChunked(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	body := strings.Repeat("z", 100<<10)
	resp, raw := kbCall(t, srv, "POST", "/v1/knowledge/imports?knowledgeBase=me", "bob-token", strings.NewReader(body), map[string]string{"Content-Type": "application/zip"})
	if resp.StatusCode != 202 {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	c := f.callsTo("/v1/knowledge/imports")[0]
	if c.ContentLength != int64(len(body)) {
		t.Fatalf("idp-cmi saw a length of %d, the member sent %d", c.ContentLength, len(body))
	}
	for _, te := range c.TransferEncoding {
		if te == "chunked" {
			t.Fatalf("the import reached idp-cmi chunked: %v", c.TransferEncoding)
		}
	}
}

func TestKnowledgeImportWithoutALengthIsRefusedAt411BeforeIdpCMIIsAsked(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	pr, pw := io.Pipe()
	go func() { _, _ = pw.Write([]byte("PK\x03\x04")); _ = pw.Close() }()
	req, _ := http.NewRequest("POST", srv.URL+"/v1/knowledge/imports?knowledgeBase=me", pr) // a body of unknown length: chunked
	req.Header.Set("Authorization", "Bearer bob-token")
	req.Header.Set("Content-Type", "application/zip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if code, _ := problemOf(t, raw); resp.StatusCode != 411 || code != "LENGTH_REQUIRED" || f.count() != 0 {
		t.Fatalf("%d %s, %d calls", resp.StatusCode, raw, f.count())
	}
}

// an original may be chunked (idp-cmi reserves for it); only an import needs the length
func TestKnowledgeOriginalOfUnknownLengthStillGoes(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	f.docs["doc-1"] = map[string]any{"uri": "kb://me/a.pdf", "knowledgeBase": "me"}
	srv := kbServer(t, f.downstream())
	pr, pw := io.Pipe()
	go func() { _, _ = pw.Write([]byte("%PDF-1.4")); _ = pw.Close() }()
	req, _ := http.NewRequest("PUT", srv.URL+"/v1/knowledge/documents/doc-1/original", pr)
	req.Header.Set("Authorization", "Bearer bob-token")
	req.Header.Set("Content-Type", "application/pdf")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", err, resp)
	}
	resp.Body.Close()
}

// the pages of an import's status: `after` and `limit` reach idp-cmi (they once did not: every page was the first), and nothing else of the
// query does; a value that is not one is refused here
func TestKnowledgeImportStatusForwardsTheCursorAndTheLimit(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	get := func(q string) (int, struct {
		Entries []struct{ Path string } `json:"entries"`
		Next    string                  `json:"next"`
	}) {
		resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/imports/imp-1"+q, "bob-token", nil, nil)
		var out struct {
			Entries []struct{ Path string } `json:"entries"`
			Next    string                  `json:"next"`
		}
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}
	st, first := get("")
	if st != 200 || len(first.Entries) != 100 || first.Next != "100" {
		t.Fatalf("first page: %d %d %q", st, len(first.Entries), first.Next)
	}
	st, second := get("?after=100")
	if st != 200 || second.Entries[0].Path != "f100.pdf" || second.Next != "200" {
		t.Fatalf("after=100 did not reach idp-cmi: %d %+v %q", st, second.Entries[:1], second.Next)
	}
	st, small := get("?limit=2&after=3")
	if st != 200 || len(small.Entries) != 2 || small.Entries[0].Path != "f3.pdf" || small.Next != "5" {
		t.Fatalf("limit=2&after=3: %d %+v %q", st, small.Entries, small.Next)
	}
	st, last := get("?after=200&limit=1000")
	if st != 200 || len(last.Entries) != 50 || last.Next != "" {
		t.Fatalf("the last page has no next: %d %d %q", st, len(last.Entries), last.Next)
	}
	// every entry once when a reader follows next
	seen := map[string]int{}
	after := ""
	for i := 0; i < 10; i++ {
		_, pg := get(after)
		for _, e := range pg.Entries {
			seen[e.Path]++
		}
		if pg.Next == "" {
			break
		}
		after = "?after=" + pg.Next
	}
	if len(seen) != 250 {
		t.Fatalf("%d entries read", len(seen))
	}
	for p, n := range seen {
		if n != 1 {
			t.Fatalf("%s read %d times", p, n)
		}
	}
	for _, c := range f.callsTo("/v1/knowledge/imports/") {
		if strings.Contains(c.URI, "subject") {
			t.Fatalf("%s: naming another member is not forwarded", c.URI)
		}
	}
	n := f.count()
	get("?subject=alice&after=1")
	if u := f.callsTo("/v1/knowledge/imports/"); strings.Contains(u[len(u)-1].URI, "subject") || !strings.Contains(u[len(u)-1].URI, "after=1") {
		t.Fatalf("%s", u[len(u)-1].URI)
	}
	_ = n
}

func TestKnowledgeImportStatusRefusesACursorOrALimitThatIsNotOneBeforeIdpCMIIsAsked(t *testing.T) {
	f := newFakeCMI(t, map[string]string{"bob-token": "bob"})
	srv := kbServer(t, f.downstream())
	for _, q := range []string{"?after=abc", "?after=-1", "?after=1.5", "?after=", "?after=%20", "?after=1;2", "?after=99999999999", "?after=" + strings.Repeat("9", 50),
		"?limit=0", "?limit=-5", "?limit=+5", "?limit=007", "?limit=1001", "?limit=x", "?limit=1.5", "?limit=99999999999", "?limit=1%0A", "?after=1&limit=0"} {
		resp, raw := kbCall(t, srv, "GET", "/v1/knowledge/imports/imp-1"+q, "bob-token", nil, nil)
		if q == "?after=" { // an empty value is no value
			if resp.StatusCode != 200 {
				t.Errorf("%s: %d", q, resp.StatusCode)
			}
			continue
		}
		if code, _ := problemOf(t, raw); resp.StatusCode != 422 || code != "INVALID" {
			t.Errorf("%s: %d %s", q, resp.StatusCode, raw)
		}
	}
	if n := len(f.callsTo("/v1/knowledge/imports/")); n != 1 { // only the empty `after`, which is none
		t.Fatalf("idp-cmi was asked %d times for values that are not cursors or limits", n)
	}
	resp, _ := kbCall(t, srv, "GET", "/v1/knowledge/imports/imp-1?after=0&limit=1000", "bob-token", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("the edges are values: %d", resp.StatusCode)
	}
	resp, _ = kbCall(t, srv, "GET", "/v1/knowledge/imports/imp-1?limit=1", "bob-token", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("limit 1: %d", resp.StatusCode)
	}
}
