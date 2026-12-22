package integration

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
)

// What a caller is told of a failure, and the limits of its texts (ADR-0001 D80, D83), on a real PostgreSQL.

type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer l.b.Reset()
	return l.b.String()
}

func (e *env) owner(q string, args ...any) {
	e.t.Helper()
	conn, err := pgx.Connect(e.t.Context(), e.ownerURL)
	if err != nil {
		e.t.Fatal(err)
	}
	defer conn.Close(e.t.Context())
	if tag, err := conn.Exec(e.t.Context(), q, args...); err != nil || tag.RowsAffected() != 1 {
		e.t.Fatalf("%v %v", tag, err)
	}
}

func (e *env) usOps(manifest string) {
	e.t.Helper()
	e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US"})
	e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{"approver"}})
	e.must(201, "POST", "/api/v1/apps", "alice", manifest)
	e.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", map[string]any{"version": "1.2.0", "config": map[string]any{"region": "us"}})
}

// T1, T3, T4: neither the answer, nor the record, nor its replay says where idp-host is; the log does.
func TestAFailedActionSaysWhatFailedAndNotWhere(t *testing.T) {
	e := newEnv(t)
	e.usOps(strings.Replace(ordersManifest, "WEBHOOK", e.hook.srv.URL+"/hooks/hold", 1))
	log := &lockedLog{}
	e.app.Log = slog.New(slog.NewTextHandler(log, nil))
	host := e.app.Dispatcher.Host
	host.Name = "idp-host"
	where, _ := url.Parse(host.Endpoint)
	const file = "/run/secrets/host/token"
	ask := map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": "the question of bob"}}
	read := func(want int, key string) map[string]string { // everything that hands the record out
		return map[string]string{
			"the replay":               fmt.Sprint(e.must(want, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", ask, "Idempotency-Key", key)),
			"the member's records":     fmt.Sprint(e.must(200, "GET", "/v1/workspaces/us-ops/invocations", "bob", nil)),
			"the administrator's list": fmt.Sprint(e.must(200, "GET", "/api/v1/workspaces/us-ops/invocations", "alice", nil)),
		}
	}
	answers := func(status int, body string) func() {
		return func() { e.host.replies = func(recorded) (int, string) { return status, body } }
	}
	for i, c := range []struct {
		name   string
		set    func()
		status int
		said   string
		log    string
	}{
		{"4xx", answers(403, `{"error":{"code":"FORBIDDEN","message":"at http://db.internal:5432"}}`), 409, "idp-host answered 403 FORBIDDEN", where.Host},
		{"5xx", answers(503, `{}`), 502, "idp-host answered 503 HTTP_503", where.Host},
		{"not reached", func() { host.Endpoint = "http://127.0.0.1:1" }, 502, "idp-host unreachable", "127.0.0.1:1"},
		{"no credential file", func() {
			host.Auth, host.Token = dispatch.AuthStatic, func() (string, error) {
				return "", transport.Hide("the credential could not be read", errors.New("open "+file+": permission denied"))
			}
		}, 502, "no credential for idp-host: the credential could not be read", file},
	} {
		c.set()
		log.take()
		key := fmt.Sprintf("key-%d", i)
		out := e.must(c.status, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", ask, "Idempotency-Key", key)
		if out["error"].(map[string]any)["message"] != c.said {
			t.Errorf("%s: %v", c.name, out["error"])
		}
		said := log.take()
		if strings.Count(said, "\n") != 1 || !strings.Contains(said, c.log) || strings.Contains(said, "the question of bob") || strings.Contains(said, e.tokens["bob"]) {
			t.Errorf("%s: the log: %s", c.name, said)
		}
		all := read(c.status, key)
		all["the answer"] = fmt.Sprint(out)
		for what, s := range all {
			if strings.Contains(s, where.Host) || strings.Contains(s, "127.0.0.1:1 ") || strings.Contains(s, file) || strings.Contains(s, "db.internal") || !strings.Contains(s, c.said) {
				t.Errorf("%s, %s: %s", c.name, what, s)
			}
		}
	}

	// a record of an earlier version holds the address: it is taken out where the record is read, and the row stays as it is
	e.owner(`UPDATE action_invocations SET error = jsonb_build_object('code', 'TARGET_REJECTED', 'message', 'http://idp-host.idp-host.svc.cluster.local:8450 answered 409 CONFLICT') WHERE idempotency_key = 'key-0'`)
	for what, s := range read(409, "key-0") {
		if strings.Contains(s, "svc.cluster.local") || !strings.Contains(s, "目标系统 answered 409 CONFLICT") {
			t.Errorf("a record of before, %s: %s", what, s)
		}
	}
}

// Section 4 item 3: the reasons of a failed erasure, also of one recorded before.
func TestAnErasuresReasonsNameNoAddress(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.openEraser()
	id := h.requestAndApprove(h6Subject, "key-address-001")
	h.owner(`UPDATE erasures SET domains = '{"files": {"status": "failed", "rows": 0, "error": "object store delete: Delete \"http://files-s3.internal:9000/files/t/o\": dial tcp 10.0.0.9:9000: refused"}}' WHERE id = $1::uuid`, id)
	for what, s := range map[string]string{"one": fmt.Sprint(h.erasureStatus(id)), "the list": fmt.Sprint(h.must(200, "GET", "/api/v1/erasures", "era1", nil))} {
		if strings.Contains(s, "files-s3") || strings.Contains(s, "10.0.0.9") || !strings.Contains(s, "object store delete") {
			t.Errorf("%s: %s", what, s)
		}
	}
}

// T10: every text the contract limits in characters takes that many Chinese ones, and refuses one more without repeating them.
func TestTheLimitsOfTextsAreCharacters(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.openEraser()
	han := func(n int) string { return strings.Repeat("单", n) }
	serial := 0
	next := func() string { serial++; return fmt.Sprintf("n%d", serial) }
	item := func(external, ref, entity string) map[string]any {
		return map[string]any{"externalRef": external, "kind": "task", "title": "T", "ref": map[string]any{"system": "external", "kind": "x", "id": ref}, "entities": []any{map[string]any{"type": "order", "id": entity}}}
	}
	const items, closing = "/v1/workspaces/us-ops/inbox/items", "/v1/workspaces/us-ops/inbox/close"
	app := func(title, publisher string) map[string]any {
		return map[string]any{"schemaVersion": "idp.workspace.app/v1", "name": next(), "version": "1.0.0", "title": title, "publisher": publisher, "capabilities": []string{}, "actions": []any{}}
	}
	// each is asked with n characters and gives the answer
	for name, c := range map[string]struct {
		limit int
		ask   func(text string) (int, map[string]any)
	}{
		"displayName": {200, func(s string) (int, map[string]any) {
			return h.call("POST", "/api/v1/workspaces", "alice", map[string]any{"name": next(), "displayName": s})
		}},
		"the member's subject": {256, func(s string) (int, map[string]any) {
			return h.call("PUT", "/api/v1/workspaces/us-ops/members/"+url.PathEscape(s), "alice", map[string]any{"roles": []string{}})
		}},
		"the app's title":     {200, func(s string) (int, map[string]any) { return h.call("POST", "/api/v1/apps", "alice", app(s, "p")) }},
		"the app's publisher": {200, func(s string) (int, map[string]any) { return h.call("POST", "/api/v1/apps", "alice", app("t", s)) }},
		"the reason of a revocation": {500, func(s string) (int, map[string]any) {
			m := app("t", "p")
			h.must(201, "POST", "/api/v1/apps", "alice", m)
			return h.call("POST", "/api/v1/apps/"+m["name"].(string)+"/1.0.0/revoke", "alice", map[string]any{"reason": s})
		}},
		"the reason of an erasure": {500, func(s string) (int, map[string]any) {
			return h.call("POST", "/api/v1/erasures", "era1", map[string]any{"subject": "gone-" + next(), "reason": s}, "Idempotency-Key", "key-reason-"+next())
		}},
		"externalRef":    {256, func(s string) (int, map[string]any) { return h.call("POST", items, "svc-eer", item(s, "1", "1")) }},
		"ref.id":         {256, func(s string) (int, map[string]any) { return h.call("POST", items, "svc-eer", item(next(), s, "1")) }},
		"an entity's id": {256, func(s string) (int, map[string]any) { return h.call("POST", items, "svc-eer", item(next(), "1", s)) }},
		"the entity of a context": {256, func(s string) (int, map[string]any) {
			return h.call("PUT", "/v1/workspaces/us-ops/context", "bob", map[string]any{"entities": []any{map[string]any{"type": "order", "id": s}}})
		}},
		"the thread of a context": {256, func(s string) (int, map[string]any) {
			return h.call("PUT", "/v1/workspaces/us-ops/context", "bob", map[string]any{"entities": []any{}, "thread": s})
		}},
		"the outcome": {64, func(s string) (int, map[string]any) {
			ref := next()
			h.must(201, "POST", items, "svc-eer", item(ref, "1", "1"))
			return h.call("POST", closing, "svc-eer", map[string]any{"externalRef": ref, "status": "resolved", "outcome": s})
		}},
		"the note": {2000, func(s string) (int, map[string]any) {
			ref := next()
			h.must(201, "POST", items, "svc-eer", item(ref, "1", "1"))
			return h.call("POST", closing, "svc-eer", map[string]any{"externalRef": ref, "status": "resolved", "outcome": "done", "note": s})
		}},
	} {
		if st, out := c.ask(han(c.limit)); st != 200 && st != 201 {
			t.Errorf("%s: %d characters: %d %.200s", name, c.limit, st, fmt.Sprint(out))
		}
		if st, out := c.ask(han(c.limit + 1)); st != 422 || strings.Contains(fmt.Sprint(out), "单") {
			t.Errorf("%s: %d characters: %d %.200s", name, c.limit+1, st, fmt.Sprint(out))
		}
	}
}
