package integration

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"idp-workspace/internal/apptoken"
)

// A member's answer to the agent's questions (ADR-0001 D125), relayed to idp-host: whose question it is, what reaches idp-host, how its refusals come
// back, and what the log has of it.
func TestAMemberAnswersTheQuestionsOfTheirRun(t *testing.T) {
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

	path := func(ws, run, call string) string {
		return "/v1/workspaces/" + ws + "/runs/" + run + "/tool-calls/" + call + "/answer"
	}
	status, answer := 200, `{"toolCallId":"call_1","status":"DONE"}`
	e.host.mu.Lock()
	previous := e.host.replies
	e.host.replies = func(r recorded) (int, string) {
		if !strings.HasSuffix(r.Path, "/answer") {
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
			if strings.Contains(r.Path, "/tool-calls/") {
				n++
			}
		}
		return n
	}

	// bob's own run, in each of the three forms: his credential and his answer, and nothing else; idp-host's answer as it is
	for body, sent := range map[string]string{
		` { "answers" : [ {"selected":[0,2],"text":"SECRET & <x>"}, {"text":"SECRET"}, {} ] } `: `{"answers":[{"selected":[0,2],"text":"SECRET & <x>"},{"text":"SECRET"},{}]}`,
		`{"reply":"SECRET: 字"}`: `{"reply":"SECRET: 字"}`,
		`{"skip":true}`:         `{"skip":true}`,
	} {
		if out := e.must(200, "POST", path("us-ops", run, "call_1"), "bob", body); out["toolCallId"] != "call_1" || out["status"] != "DONE" {
			t.Errorf("the answer: %v", out)
		}
		saw := e.host.last()
		if got := strings.NewReplacer(`\u0026`, "&", `\u003c`, "<", `\u003e`, ">").Replace(string(saw.Raw)); saw.Path != "/v1/runs/"+run+"/tool-calls/call_1/answer" || saw.Auth != "Bearer "+e.tokens["bob"] || got != sent {
			t.Errorf("idp-host saw %s %s %s", saw.Path, saw.Auth, got)
		}
	}

	// nobody else, an administrator included; nor bob himself by way of another workspace, or for a run he did not start; nor an app or a service
	app, _, err := e.tickets.Signer.Issue(apptoken.Claims{Subject: "bob", Tenant: e.tenantA, Workspace: "us-ops", App: "orders", AppVersion: "1.2.0", Roles: []string{"ws-member"}})
	if err != nil {
		t.Fatal(err)
	}
	e.tokens["bob's app"] = app
	say := map[string]any{"reply": "SECRET"}
	before := asked()
	for _, c := range []struct {
		who, ws, run, call string
		status             int
		code               string
	}{
		{"carol", "us-ops", run, "call_1", 404, "NOT_FOUND"},
		{"alice", "us-ops", run, "call_1", 404, "NOT_FOUND"},
		{"dan", "us-ops", run, "call_1", 404, "NOT_FOUND"},
		{"erin", "us-ops", run, "call_1", 404, "NOT_FOUND"},
		{"bob", "eu-ops", run, "call_1", 404, "NOT_FOUND"},
		{"bob", "us-ops", "ws_other", "call_1", 404, "NOT_FOUND"},
		{"bob", "us-ops", run, "call_1%2Fdecide", 404, "NOT_FOUND"},
		{"bob's app", "us-ops", run, "call_1", 401, "UNAUTHENTICATED"},
		{"svc-eer", "us-ops", run, "call_1", 403, "FORBIDDEN"},
	} {
		if out := e.must(c.status, "POST", path(c.ws, c.run, c.call), c.who, say); code(out) != c.code {
			t.Errorf("%s, %s, %s: %v", c.who, c.ws, c.call, out)
		}
	}
	// a confirmation is not an answer, and an answer is not a confirmation: each route takes its own body and leads to its own
	e.must(400, "POST", path("us-ops", run, "call_1"), "bob", map[string]any{"decision": "confirm"})
	e.must(400, "POST", strings.Replace(path("us-ops", run, "call_1"), "/answer", "/decide", 1), "bob", say)
	e.must(422, "POST", path("us-ops", run, "call_1"), "bob", map[string]any{"answers": []any{map[string]any{"selected": []int{8}}}})
	if n := asked() - before; n != 0 {
		t.Errorf("idp-host was asked %d times", n)
	}

	// idp-host's refusals keep their status and code; an idp-host that does not know the route answers in plain text
	for _, c := range []struct {
		status int
		answer string
		code   string
	}{{409, "CONFLICT", "CONFLICT"}, {422, "INVALID", "INVALID"}, {404, "NOT_FOUND", "NOT_FOUND"}, {410, "GONE", "GONE"}, {404, "", "HTTP_404"}} {
		body := "404 page not found\n"
		if c.answer != "" {
			body = fmt.Sprintf(`{"error":{"code":%q,"message":"why"}}`, c.answer)
		}
		replies(c.status, body)
		if out := e.must(c.status, "POST", path("us-ops", run, "call_1"), "bob", say); code(out) != c.code {
			t.Errorf("%d %s: %v", c.status, c.answer, out)
		}
	}
	replies(500, `{"error":{"code":"INTERNAL","message":"SECRET"}}`)
	e.must(502, "POST", path("us-ops", run, "call_1"), "bob", say)

	// the log says that a question was answered, in which form, how long it was and by whom, and has none of the words
	got := log.String()
	for _, line := range []string{"form=answers characters=18", "form=reply characters=9", "form=skip characters=0"} {
		if !strings.Contains(got, fmt.Sprintf("question answered\" run=%s call=call_1 %s subject=bob", run, line)) {
			t.Errorf("the log has no %q: %s", line, got)
		}
	}
	if strings.Count(got, "question answered") != 3 || strings.Contains(got, "SECRET") {
		t.Errorf("the log: %s", got)
	}
}
