package integration

// The refresh of a surface through the workspace (platform docs/adr/surface-refresh-design.md 2.4, attack rows F2, F14, F15; ADR-0001 D53, D54).

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

const surfaceView = `{"snapshot":{"type":"ACTIVITY_SNAPSHOT"},"bound":{"sources":[],"ms":1,"inputs":[],"refresh":true},"asOf":"2026-12-22T09:30:00Z"}`

const deskManifest = `{"schemaVersion": "idp.workspace.app/v1", "name": "desk", "version": "1.0.0", "title": "Desk", "publisher": "IDP", "capabilities": [],
  "actions": [{"name": "ask", "title": "Ask", "roles": ["analyst"], "schedulable": true, "target": {"kind": "host.run", "agent": "profit"},
    "input": {"type": "object", "required": ["message"], "properties": {"message": {"type": "string"}}, "additionalProperties": false}}]}`

// surfaceHost puts a double before the fake idp-host that answers the two surface routes and records every request to them.
type surfaceHost struct {
	mu     sync.Mutex
	seen   []string
	status int
	answer string
}

func (s *surfaceHost) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func (s *surfaceHost) say(status int, answer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.answer = status, answer
}

func newSurface(t *testing.T) (*h6, *surfaceHost, string) {
	t.Helper()
	h := newH6(t)
	h.setup()
	s := &surfaceHost{status: 200, answer: surfaceView}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/surface") {
			h.host.serve(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.seen = append(s.seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(raw))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = io.WriteString(w, s.answer)
	}))
	t.Cleanup(srv.Close)
	h.a.Dispatcher.Host.Endpoint = srv.URL
	h.must(201, "POST", "/api/v1/apps", "alice", deskManifest)
	h.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/desk", "alice", map[string]any{"version": "1.0.0", "config": map[string]any{}})
	h.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{"analyst"}})
	out := h.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", map[string]any{"app": "desk", "action": "ask", "input": map[string]any{"message": "profit?"}})
	return h, s, out["result"].(map[string]any)["id"].(string)
}

func TestARefreshIsRelayedForTheMemberWhoStartedTheRunAndLeavesNoTrace(t *testing.T) {
	h, s, run := newSurface(t)
	path := "/v1/workspaces/us-ops/runs/" + run + "/surface"
	eventually(t, "the run's inbox item", func() bool { return h.count(`SELECT count(*) FROM inbox_items`) == 1 })
	rows := func() [3]int {
		return [3]int{h.count(`SELECT count(*) FROM action_invocations`), h.count(`SELECT count(*) FROM inbox_items`), len(h.conversations("bob"))}
	}
	before := rows()
	out := h.must(200, "POST", path+"/refresh", "bob", ` { "set" : { "/targetPct" : 41 } } `)
	if out["asOf"] != "2026-12-22T09:30:00Z" || out["snapshot"] == nil || out["bound"] == nil {
		t.Fatalf("%v", out)
	}
	h.must(200, "GET", path, "bob", nil)
	bearer := "Bearer " + h.tokens["bob"]
	want := []string{"POST /v1/runs/" + run + "/surface/refresh " + bearer + ` {"set":{"/targetPct":41}}`, "GET /v1/runs/" + run + "/surface " + bearer + " "}
	if got := s.requests(); !slices.Equal(got, want) {
		t.Fatalf("idp-host saw %q", got)
	}
	if after := rows(); after != before {
		t.Fatalf("invocations, items, conversations: %v before, %v after", before, after)
	}
	s.say(404, `{"error":{"code":"NOT_FOUND","message":"never refreshed"}}`)
	if st, out := h.call("GET", path, "bob", nil); st != 204 || out != nil { // nothing is stored: an answer, not a failure
		t.Fatalf("%d %v", st, out)
	}
	s.say(502, `{"error":{"code":"INTERNAL","message":"x"}}`)
	if st, out := h.call("GET", path, "bob", nil); st != 502 {
		t.Fatalf("another refusal stays one: %d %v", st, out)
	}
	if st, out := h.call("POST", path+"/refresh", "bob", `{"set":{"/targetPct":41.0}}`); st != 422 || code(out) != "surface.set_invalid" || len(s.requests()) != 4 {
		t.Fatalf("%d %v, idp-host saw %d requests", st, out, len(s.requests()))
	}
}

func TestASurfaceOfAnotherMemberOrWorkspaceIsRefusedAsItsEventsAre(t *testing.T) {
	h, s, run := newSurface(t)
	h.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "eu-ops", "displayName": "EU"})
	h.must(200, "PUT", "/api/v1/workspaces/eu-ops/members/bob", "alice", map[string]any{"roles": []string{"analyst"}})
	for _, c := range []struct{ name, ws, run, who string }{
		{"another member", "us-ops", run, "carol"}, {"the tenant's administrator", "us-ops", run, "alice"}, {"another tenant", "us-ops", run, "erin"},
		{"another workspace of the same member", "eu-ops", run, "bob"}, {"not a member", "us-ops", run, "dan"}, {"a run nobody started", "us-ops", "ws_none", "bob"},
	} {
		base := "/v1/workspaces/" + c.ws + "/runs/" + c.run
		st, events := h.call("GET", base+"/events", c.who, nil)
		if st != 404 {
			t.Fatalf("%s: the events answer %d", c.name, st)
		}
		// a body that would be refused too: who asks is settled first
		for _, r := range [][3]string{{"POST", "/surface/refresh", `{"set":{}}`}, {"POST", "/surface/refresh", `nonsense`}, {"GET", "/surface", ""}} {
			var body any
			if r[2] != "" {
				body = r[2]
			}
			got, out := h.call(r[0], base+r[1], c.who, body)
			if got != 404 || code(out) != code(events) || out["error"].(map[string]any)["message"] != events["error"].(map[string]any)["message"] {
				t.Errorf("%s: %s %s: %d %v, the events said %v", c.name, r[0], r[1], got, out, events)
			}
		}
	}
	if got := s.requests(); len(got) != 0 {
		t.Fatalf("idp-host saw %q", got)
	}
}

func TestARefreshPassesTheGatesOfItsActionAgain(t *testing.T) {
	refused := func(t *testing.T, h *h6, s *surfaceHost, run string, status int, want string) {
		t.Helper()
		path := "/v1/workspaces/us-ops/runs/" + run + "/surface"
		if st, out := h.call("POST", path+"/refresh", "bob", `{"set":{}}`); st != status || code(out) != want {
			t.Errorf("the refresh: %d %v (want %d %s)", st, out, status, want)
		}
		if got := s.requests(); len(got) != 0 {
			t.Errorf("idp-host saw %q", got)
		}
		// what is stored is the member's own, like the run's events: it stays readable (D53)
		h.must(200, "GET", path, "bob", nil)
	}
	t.Run("the app's release is revoked", func(t *testing.T) {
		h, s, run := newSurface(t)
		h.must(200, "POST", "/api/v1/apps/desk/1.0.0/revoke", "alice", map[string]any{"reason": "withdrawn"})
		refused(t, h, s, run, 409, "APP_REVOKED")
	})
	t.Run("the app is no longer installed", func(t *testing.T) {
		h, s, run := newSurface(t)
		if st, out := h.call("DELETE", "/api/v1/workspaces/us-ops/installations/desk", "alice", nil); st > 299 {
			t.Fatalf("%d %v", st, out)
		}
		refused(t, h, s, run, 404, "APP_NOT_INSTALLED")
	})
	t.Run("the member lost the role of the action", func(t *testing.T) {
		h, s, run := newSurface(t)
		h.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{}})
		refused(t, h, s, run, 403, "FORBIDDEN")
	})
	t.Run("the member's erasure is approved", func(t *testing.T) {
		h, s, run := newSurface(t)
		h.openEraser() // no worker: the approval stands, nothing is erased yet
		h.requestAndApprove("bob", "key-surface-0001")
		refused(t, h, s, run, 409, "SUBJECT_ERASED")
	})
}
