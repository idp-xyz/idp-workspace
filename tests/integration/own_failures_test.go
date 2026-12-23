package integration

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/blob"
	"idp-workspace/internal/apptoken"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/files"
	"idp-workspace/internal/transport"
)

// Whose failure it is (ADR-0001 D103) and what the log names (D104), through the real chain and a real PostgreSQL.

func invokes(status int) string {
	return fmt.Sprintf(`idp_workspace_http_requests_total{route="POST /v1/workspaces/{ws}/actions/invoke",status="%d"}`, status)
}

func failed(target, outcome string) string {
	return fmt.Sprintf(`idp_workspace_invocations_total{target="%s",status="failed",outcome="%s"}`, target, outcome)
}

// counted fails for each other outcome, of any target, that a failed action was counted under.
func (e *env) counted(what string, want map[string]string) {
	e.t.Helper()
	got := map[string]string{}
	for _, target := range []string{"host.run", "eer.decision", "webhook"} {
		for _, o := range []string{"refused", "unavailable", "internal", "credential"} {
			if v := e.series(failed(target, o)); v != "" {
				got[target+" "+o] = v
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		e.t.Errorf("%s: counted %v, want %v", what, got, want)
	}
}

// The workspace's own key does not sign: a 500 of its own, and nothing is said of idp-host, which was never asked.
func TestAFileTicketThatIsNotSignedIsTheWorkspacesFailure(t *testing.T) {
	e := newEnv(t)
	e.orders()
	log := &lockedLog{}
	e.app.Log = slog.New(slog.NewTextHandler(log, nil))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := apptoken.New("https://workspace.it.example", key)
	if err != nil {
		t.Fatal(err)
	}
	key.D = new(big.Int) // the signer holds this key: from here on it signs nothing
	good := e.app.Dispatcher.Tickets
	e.app.Dispatcher.Tickets = &files.Ticketer{Signer: signer, TTL: time.Hour}

	out := e.must(500, "POST", invokePath, "bob", askTheHost, "Idempotency-Key", "key-of-the-broken-signer")
	if want := map[string]any{"code": "INTERNAL", "message": "the file ticket could not be made"}; !reflect.DeepEqual(out["error"], want) {
		t.Errorf("the answer: %v", out["error"])
	}
	if e.host.count() != 0 {
		t.Error("idp-host was called")
	}
	e.becomes(invokes(500), "1")
	if v := e.series(invokes(502)); v != "" {
		t.Errorf("counted as a failure of the system behind it: %s", v)
	}
	e.counted("not signed", map[string]string{"host.run internal": "1"})
	if said := log.take(); strings.Count(said, "\n") != 1 || !strings.Contains(said, "an action was not taken by its target") || !strings.Contains(said, "code=INTERNAL outcome=internal ") {
		t.Errorf("the log: %s", said)
	}

	// known (D103): the attempt is recorded, so its Idempotency-Key answers 500 after the key is mended too; a new one does not
	e.app.Dispatcher.Tickets = good
	st, _, h := e.callH("POST", invokePath, "bob", askTheHost, "Idempotency-Key", "key-of-the-broken-signer")
	if st != 500 || h.Get("Idempotent-Replayed") != "true" {
		t.Errorf("the replay: %d %v", st, h)
	}
	e.becomes(invokes(500), "2")
	e.must(201, "POST", invokePath, "bob", askTheHost)
	e.counted("a replay is no other attempt", map[string]string{"host.run internal": "1"})
}

// No credential for the call: the member is told what they were told before, and the target is not counted as failing.
func TestAMissingCredentialIsNotTheTargetsFailure(t *testing.T) {
	e := newEnv(t)
	e.orders()
	log := &lockedLog{}
	e.app.Log = slog.New(slog.NewTextHandler(log, nil))
	d := e.app.Dispatcher
	d.Host.Name, d.EER.Name = "idp-host", "idp-eer"
	unreadable := func() (string, error) {
		return "", transport.Hide("the credential could not be read", errors.New("open /run/secrets/token: permission denied"))
	}
	want := map[string]string{}
	for i, c := range []struct {
		what   string
		set    func()
		body   map[string]any
		target string
		said   string
		logged bool
	}{
		{"idp-host's", func() { d.Host.Auth, d.Host.Token = dispatch.AuthStatic, unreadable }, askTheHost, "host.run", "no credential for idp-host: the credential could not be read", true},
		{"idp-eer's", func() { d.EER.Token = unreadable }, askTheEER, "eer.decision", "no credential for idp-eer: the credential could not be read", true},
		{"the secret webhooks are signed with", func() { d.WebhookSecret = nil }, askTheHook, "webhook", "no webhook signing secret is configured", false},
	} {
		c.set()
		log.take()
		out := e.must(502, "POST", invokePath, "bob", c.body)
		if want := map[string]any{"code": "TARGET_UNAVAILABLE", "message": c.said}; !reflect.DeepEqual(out["error"], want) {
			t.Errorf("%s: the answer: %v", c.what, out["error"])
		}
		inv, _ := out["invocation"].(map[string]any)
		if _, told := inv["outcome"]; told || len(out) != 2 || inv["status"] != "failed" || !reflect.DeepEqual(inv["error"], out["error"]) {
			t.Errorf("%s: the answer: %v", c.what, out)
		}
		e.becomes(invokes(502), fmt.Sprint(i+1))
		want[c.target+" credential"] = "1"
		e.counted(c.what, want)
		if said := log.take(); strings.Contains(said, "code=TARGET_UNAVAILABLE outcome=credential ") != c.logged {
			t.Errorf("%s: the log: %s", c.what, said)
		}
	}
	if e.host.count()+e.eer.count()+e.hook.count() != 0 {
		t.Error("a target was called")
	}
}

// The two log lines any route can end in: the route's pattern, never the path; and of the call that failed the address, never the path nor the query.
func TestAFailedRequestAboutARunIsLoggedWithoutTheRun(t *testing.T) {
	e := newEnv(t)
	e.orders()
	log := &lockedLog{}
	e.app.Log = slog.New(slog.NewJSONHandler(log, nil))
	run := e.must(201, "POST", invokePath, "bob", askTheHost)["result"].(map[string]any)["id"].(string)
	e.app.Dispatcher.Host.Endpoint = "http://127.0.0.1:1" // nothing listens there
	const route = "GET /v1/workspaces/{ws}/runs/{run}"
	for _, c := range []struct {
		what, path        string
		before            func()
		status            int
		msg, route, field string
		says              string
	}{
		{"a run", "/v1/workspaces/us-ops/runs/" + run, func() {}, 502, "a call to another system failed", route, "cause", "Get http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused"},
		{"its events from one on", "/v1/workspaces/us-ops/runs/" + run + "/events?after=evt-4711&limit=5", func() {}, 502, "a call to another system failed", route + "/events", "cause", "Get http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused"},
		{"a run, and no database", "/v1/workspaces/us-ops/runs/" + run, e.store.Close, 500, "request failed", route, "error", "closed pool"},
	} {
		c.before()
		log.take()
		e.must(c.status, "GET", c.path, "bob", nil)
		said := log.take()
		var line map[string]any
		if err := json.Unmarshal([]byte(said), &line); err != nil {
			t.Fatalf("%s: not one line: %v: %s", c.what, err, said)
		}
		if _, path := line["path"]; path || line["msg"] != c.msg || line["route"] != c.route || line[c.field] != c.says {
			t.Errorf("%s: the log: %s", c.what, said)
		}
		for _, id := range []string{run, "us-ops", "evt-4711", "?", "/v1/runs"} {
			if strings.Contains(said, id) {
				t.Errorf("%s: the log has %q: %s", c.what, id, said)
			}
		}
	}
}

// nowhere is an object store that nothing answers for. The address of a request to it ends in the tenant's id and the file's.
func nowhere() *blob.S3 {
	return &blob.S3{Endpoint: &url.URL{Scheme: "http", Host: "127.0.0.1:1"}, Bucket: "files", Region: "us-east-1", AccessKey: "a", SecretKey: "s", HTTP: &http.Client{Timeout: 5 * time.Second}}
}

// A file whose content cannot be read: the log says which system did not answer and not which file. What it says of a database error is all of it.
func TestAFileThatCannotBeReadIsLoggedWithoutTheFile(t *testing.T) {
	e := newEnv(t)
	e.orders()
	e.store.Blobs = &memBlobs{objs: map[string][]byte{}}
	log := &lockedLog{}
	e.app.Log = slog.New(slog.NewJSONHandler(log, nil))
	file := e.must(201, "POST", "/v1/workspaces/us-ops/files?name=offer.txt", "bob", "the offer")["id"].(string)
	ticket, err := e.tickets.Read(e.tenantA, "bob", "bob", file, "ws_7f3a")
	if err != nil {
		t.Fatal(err)
	}
	const member, sandbox = "GET /v1/workspaces/{ws}/files/{id}/content", "GET /internal/v1/files/content"
	for _, c := range []struct {
		what                    string
		before                  func()
		url, bearer, route, why string
	}{
		{"the object store does not answer the member", func() { e.store.Blobs = nowhere() }, e.api.URL + "/v1/workspaces/us-ops/files/" + file + "/content", e.tokens["bob"], member,
			"object store get: Get http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused"},
		{"nor the sandbox", func() {}, e.internal.URL + "/internal/v1/files/content", ticket, sandbox,
			"object store get: Get http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused"},
		{"the database refuses", func() {
			conn, err := pgx.Connect(t.Context(), e.ownerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(t.Context())
			if _, err := conn.Exec(t.Context(), `ALTER TABLE member_files RENAME TO member_files_gone`); err != nil {
				t.Fatal(err)
			}
		}, e.api.URL + "/v1/workspaces/us-ops/files/" + file + "/content", e.tokens["bob"], member, `ERROR: relation "member_files" does not exist (SQLSTATE 42P01)`},
	} {
		c.before()
		log.take()
		req, _ := http.NewRequest("GET", c.url, nil)
		req.Header.Set("Authorization", "Bearer "+c.bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		said := log.take()
		var line map[string]any
		if err := json.Unmarshal([]byte(said), &line); err != nil || resp.StatusCode != 500 {
			t.Fatalf("%s: %d, not one line: %v: %s", c.what, resp.StatusCode, err, said)
		}
		if line["msg"] != "request failed" || line["route"] != c.route || line["error"] != c.why {
			t.Errorf("%s: the log: %s", c.what, said)
		}
		for _, id := range []string{file, e.tenantA, "us-ops"} {
			if strings.Contains(said, id) {
				t.Errorf("%s: the log has %q: %s", c.what, id, said)
			}
		}
	}
}

// The worker that erases a person is told by the object store's failure which file it was; its log is not.
func TestAnErasuresLogNamesNoFile(t *testing.T) {
	h := newH6(t)
	h.setup()
	file, _ := h.upload(h6Subject, "offer.txt")
	h.openEraser()
	h.er.Blobs = nowhere()
	log := &lockedLog{}
	h.worker.Log = slog.New(slog.NewJSONHandler(log, nil))
	id := h.requestAndApprove(h6Subject, "key-of-the-log-test")
	h.worker.Once(t.Context()) // the erasure deletes the row and not the object
	h.worker.Once(t.Context()) // and the object is tried again by itself
	said := log.take()
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(said), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatalf("%v: %q", err, l)
		}
		seen[fmt.Sprint(line["msg"])] = true
		if line["error"] != "object not deleted: object store delete: Delete http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused" {
			t.Errorf("the log: %s", l)
		}
	}
	for _, msg := range []string{"erasure not complete", "erasure worker: some objects are not deleted"} {
		if !seen[msg] {
			t.Errorf("no line %q: %s", msg, said)
		}
	}
	if strings.Contains(said, file) || strings.Contains(said, h.tenantA) || !strings.Contains(said, id) {
		t.Errorf("the log names the file or the tenant, or not the erasure: %s", said)
	}
}
