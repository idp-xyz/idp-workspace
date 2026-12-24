package integration

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"idp-workspace/internal/apptoken"
)

// What a member says to a run in progress (ADR-0001 D120), relayed to idp-host: whose run it is, what reaches idp-host, how its refusals come back, and
// what the log has of it.
func TestAMemberSaysSomethingToTheirRun(t *testing.T) {
	e := newEnv(t)
	log := &logBuffer{}
	e.app.Log = slog.New(slog.NewTextHandler(log, nil))
	for _, ws := range []string{"us-ops", "eu-ops"} {
		e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": ws, "displayName": ws})
		e.must(200, "PUT", "/api/v1/workspaces/"+ws+"/members/bob", "alice", map[string]any{"roles": []string{}})
	}
	for _, who := range []string{"alice", "carol"} {
		e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/"+who, "alice", map[string]any{"roles": []string{}})
	}
	e.must(201, "POST", "/api/v1/apps", "alice", strings.Replace(ordersManifest, "WEBHOOK", e.hook.srv.URL+"/hooks/hold", 1))
	e.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", map[string]any{"version": "1.2.0", "config": map[string]any{"region": "us"}})
	started := e.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": "hi"}})
	run := started["result"].(map[string]any)["id"].(string)

	const words = "SECRET-WORDS: only October & <the late ones>"
	say := map[string]any{"content": words}
	path := func(ws, run string) string { return "/v1/workspaces/" + ws + "/runs/" + run + "/messages" }
	status, answer := 202, `{"messageId":"msg_1","runId":"`+run+`","state":"waiting","createdAt":"2026-12-24T01:00:00Z"}`
	e.host.mu.Lock()
	previous := e.host.replies
	e.host.replies = func(r recorded) (int, string) {
		if !strings.HasSuffix(r.Path, "/messages") {
			return previous(r)
		}
		return status, answer
	}
	e.host.mu.Unlock()
	replies := func(s int, a string) { e.host.mu.Lock(); defer e.host.mu.Unlock(); status, answer = s, a }
	asked := func() (n int) {
		e.host.mu.Lock()
		defer e.host.mu.Unlock()
		for _, r := range e.host.got {
			if strings.HasSuffix(r.Path, "/messages") {
				n++
			}
		}
		return n
	}

	// bob's own run: his credential, his key and his words, and nothing else; idp-host's answer as it is
	out := e.must(202, "POST", path("us-ops", run), "bob", say, "Idempotency-Key", "key-1")
	if out["messageId"] != "msg_1" || out["state"] != "waiting" || out["createdAt"] != "2026-12-24T01:00:00Z" {
		t.Errorf("the answer: %v", out)
	}
	saw := e.host.last()
	if saw.Path != "/v1/runs/"+run+"/messages" || saw.Key != "key-1" || saw.Auth != "Bearer "+e.tokens["bob"] || len(saw.Body) != 1 || saw.Body["content"] != words {
		t.Errorf("idp-host saw %+v", saw)
	}
	replies(200, `{"messageId":"msg_1","runId":"`+run+`","state":"delivered","step":2,"createdAt":"2026-12-24T01:00:00Z"}`)
	if out := e.must(200, "POST", path("us-ops", run), "bob", say, "Idempotency-Key", "key-1"); out["state"] != "delivered" || out["step"] != 2.0 {
		t.Errorf("the same key again: %v", out)
	}

	// nobody else, an administrator included; nor bob himself by way of another workspace, or for a run he did not start; nor an app or a service
	app, _, err := e.tickets.Signer.Issue(apptoken.Claims{Subject: "bob", Tenant: e.tenantA, Workspace: "us-ops", App: "orders", AppVersion: "1.2.0", Roles: []string{"ws-member"}})
	if err != nil {
		t.Fatal(err)
	}
	e.tokens["bob's app"] = app
	before := asked()
	for _, c := range []struct {
		who, ws, run string
		status       int
		code         string
	}{
		{"carol", "us-ops", run, 404, "NOT_FOUND"},
		{"alice", "us-ops", run, 404, "NOT_FOUND"},
		{"dan", "us-ops", run, 404, "NOT_FOUND"},
		{"erin", "us-ops", run, 404, "NOT_FOUND"},
		{"bob", "eu-ops", run, 404, "NOT_FOUND"},
		{"bob", "us-ops", "ws_other", 404, "NOT_FOUND"},
		{"bob's app", "us-ops", run, 401, "UNAUTHENTICATED"},
		{"svc-eer", "us-ops", run, 403, "FORBIDDEN"},
	} {
		if out := e.must(c.status, "POST", path(c.ws, c.run), c.who, say, "Idempotency-Key", "key-2"); code(out) != c.code {
			t.Errorf("%s, %s: %v", c.who, c.ws, out)
		}
	}
	e.must(422, "POST", path("us-ops", run), "bob", say) // no key
	e.must(400, "POST", path("us-ops", run), "bob", map[string]any{"content": words, "decision": "confirm"}, "Idempotency-Key", "key-2")
	if n := asked() - before; n != 0 {
		t.Errorf("idp-host was asked %d times", n)
	}

	// idp-host's refusals keep their status and code; an idp-host that does not know the route answers in plain text
	for _, c := range []struct {
		status int
		answer string
		code   string
	}{
		{409, "RUN_ENDED", "RUN_ENDED"}, {409, "RUN_ENDING", "RUN_ENDING"}, {409, "MESSAGE_NOT_TAKEN", "MESSAGE_NOT_TAKEN"}, {409, "MESSAGE_LIMIT", "MESSAGE_LIMIT"},
		{409, "CONFLICT", "CONFLICT"}, {422, "INVALID", "INVALID"}, {404, "NOT_FOUND", "NOT_FOUND"}, {404, "", "HTTP_404"},
	} {
		body := "404 page not found\n"
		if c.answer != "" {
			body = fmt.Sprintf(`{"error":{"code":%q,"message":"why"}}`, c.answer)
		}
		replies(c.status, body)
		if out := e.must(c.status, "POST", path("us-ops", run), "bob", say, "Idempotency-Key", "key-3"); code(out) != c.code {
			t.Errorf("%d %s: %v", c.status, c.answer, out)
		}
	}
	replies(500, `{"error":{"code":"INTERNAL","message":"`+words+`"}}`)
	e.must(502, "POST", path("us-ops", run), "bob", say, "Idempotency-Key", "key-3")
	e.host.mu.Lock() // and one that breaks off
	e.host.stream = func(w http.ResponseWriter, r *http.Request) bool { panic(http.ErrAbortHandler) }
	e.host.mu.Unlock()
	e.must(502, "POST", path("us-ops", run), "bob", say, "Idempotency-Key", "key-3")

	// the log says that something was said, how long it was and by whom, and has none of the words
	if got := log.String(); strings.Count(got, "message to a run relayed") != 2 || !strings.Contains(got, fmt.Sprintf("run=%s characters=%d subject=bob", run, len(words))) || !strings.Contains(got, "a call to another system failed") {
		t.Errorf("the log: %s", got)
	}
	if got := log.String(); strings.Contains(got, "SECRET") || strings.Contains(got, "late ones") {
		t.Errorf("the log has the words: %s", got)
	}
}
