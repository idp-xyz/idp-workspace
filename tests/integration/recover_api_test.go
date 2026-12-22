package integration

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"idp-workspace/adapters/identity"
	"idp-workspace/internal/api"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/runs"
)

// token signs a token of subject in tenant A that lives for ttl, and makes it the env's token of that name.
func (e *env) token(subject string, ttl time.Duration, roles ...string) {
	e.t.Helper()
	tok, err := identity.DevToken([]byte(devSecret), profile, subject, e.tenantA, roles, ttl)
	if err != nil {
		e.t.Fatal(err)
	}
	e.tokens[subject] = tok
}

// R7 (D74): the workspace's own producer name is nobody's subject on the producers' routes, not a producer's and not an administrator's.
func TestTheWorkspacesOwnProducerNameIsReserved(t *testing.T) {
	e := newEnv(t)
	wsID := e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US operations"})["workspaceId"].(string)
	e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{}})
	r := runs.Run{Tenant: e.tenantA, Workspace: wsID, Subject: "bob", RunID: "run_bob", Title: "Ask"}
	if err := (&runs.Follower{Store: e.store}).Started(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	item := map[string]any{"externalRef": "run:run_carol", "kind": "run", "title": "x — running", "ref": map[string]any{"system": "host", "kind": "run", "id": "run_carol"},
		"assignees": map[string]any{"subjects": []string{"bob"}}}
	for _, role := range []string{authorization.RoleProducer, authorization.RoleAdmin} {
		e.token(runs.Producer, time.Hour, role)
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{"POST", "/v1/workspaces/us-ops/inbox/items", item},
			{"GET", "/v1/workspaces/us-ops/inbox/produced", nil},
			{"POST", "/v1/workspaces/us-ops/inbox/close", map[string]any{"externalRef": "run:run_bob", "status": "withdrawn"}},
		} {
			if st, out := e.call(c.method, c.path, runs.Producer, c.body); st != 403 || code(out) != "FORBIDDEN" {
				t.Errorf("%s as %s: %s %s answered %d %v", runs.Producer, role, c.method, c.path, st, out)
			}
		}
	}
	items := e.must(200, "GET", "/v1/workspaces/us-ops/inbox?status=all", "bob", nil)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["status"] != "open" {
		t.Errorf("bob's inbox: %v", items)
	}
	// every other producer is served as before
	e.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", item)
	e.must(200, "GET", "/v1/workspaces/us-ops/inbox/produced", "svc-eer", nil)
	e.must(200, "POST", "/v1/workspaces/us-ops/inbox/close", "svc-eer", map[string]any{"externalRef": "run:run_carol", "status": "withdrawn"})
}

// R14 (D75): the inbox stream ends when the token it was opened with expires, and not before; what it carried until then arrived.
func TestTheInboxStreamEndsWhenItsTokenExpires(t *testing.T) {
	e := newEnv(t)
	e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US operations"})
	e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{}})
	old := api.StreamPoll
	api.StreamPoll = 50 * time.Millisecond
	t.Cleanup(func() { e.api.Close(); api.StreamPoll = old })
	e.token("bob", 3*time.Second, authorization.RoleMember)
	expires := time.Now().Add(3 * time.Second)
	stream := func() (string, time.Time, bool) {
		req, _ := http.NewRequest("GET", e.api.URL+"/v1/workspaces/us-ops/inbox/stream", nil)
		req.Header.Set("Authorization", "Bearer "+e.tokens["bob"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v", resp, err)
		}
		type read struct {
			body string
			err  error
		}
		done := make(chan read, 1)
		go func() {
			b, err := io.ReadAll(resp.Body)
			done <- read{string(b), err}
		}()
		time.Sleep(200 * time.Millisecond)
		e.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "n:" + time.Now().String(), "kind": "notification", "title": "Before the end",
			"ref": map[string]any{"system": "external", "kind": "n", "id": "1"}})
		select {
		case r := <-done:
			if r.err != nil {
				t.Errorf("the stream broke instead of ending: %v", r.err)
			}
			return r.body, time.Now(), true
		case <-time.After(6 * time.Second):
			resp.Body.Close()
			return "", time.Now(), false
		}
	}
	body, at, ended := stream()
	if !ended {
		t.Fatal("the stream outlives its token")
	}
	if at.Before(expires.Add(-1500*time.Millisecond)) || at.After(expires.Add(time.Second)) {
		t.Errorf("the stream ended %v after its token's expiry", at.Sub(expires))
	}
	if !strings.Contains(body, "Before the end") {
		t.Errorf("the stream carried %q", body)
	}
}
