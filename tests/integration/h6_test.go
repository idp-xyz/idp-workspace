package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/identity"
	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/dispatch"
)

// Conversation deletion and subject erasure (H6; ADR-0001 D37). Real PostgreSQL, a fake idp-host.

// The follower holds the stream of a run; the member deletes the conversation; then the stream ends and the follower writes the item it
// always writes at the end. It must not exist afterwards.
func TestH6FollowerCannotRecreateADeletedItem(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.host.hold = make(chan struct{})
	thread, run := h.ask("bob", "", "what is the customs hold time? "+h6Secret)
	if items := h.inboxFor("bob"); len(items) != 1 || items[0]["externalRef"] != "run:"+run {
		t.Fatalf("the run's item is not there before the deletion: %v", items)
	}
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	h.waitDeleted("bob", thread)
	if items := h.inboxFor("bob"); len(items) != 0 {
		t.Fatalf("the item survived the deletion: %v", items)
	}
	close(h.host.hold) // the stream ends: RUN_ERROR ERASED, and the follower puts its last item
	eventually(t, "the follower to finish", func() bool { return h.host.streams() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if items := h.inboxFor("bob"); len(items) != 0 {
		t.Fatalf("the follower created the item again: %v", items)
	}
	if n := h.count(`SELECT count(*) FROM inbox_items WHERE external_ref = $1`, "run:"+run); n != 0 {
		t.Fatalf("%d items in the table", n)
	}
	// the same through the producers' interface: a run that was deleted gets no item, whoever writes it
	st, out := h.call("POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "run:" + run, "kind": "run", "title": "x", "ref": map[string]any{"system": "host", "kind": "run", "id": run}})
	if st != 410 || code(out) != "GONE" {
		t.Fatalf("a producer wrote the item of a deleted run: %d %v", st, out)
	}
}

// The job is durable: HOST fails, the service restarts, HOST answers again; the job finishes with the member's own credential.
func TestH6DeletionJobSurvivesARestartAndRetriesHostFailures(t *testing.T) {
	h := newH6(t)
	h.setup()
	thread, _ := h.ask("bob", "", "first question")
	h.host.deleteReply = func(n int, _ h6Del) int {
		if n <= 2 {
			return http.StatusBadGateway
		}
		return http.StatusNoContent
	}
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	eventually(t, "two failed attempts", func() bool { return len(h.host.delCalls()) >= 2 })
	if st := h.deletionState("bob", thread); st != "deleting" {
		t.Fatalf("status while idp-host fails: %q", st)
	}
	// the service stops (before the third call can succeed it may already have); a new process takes the job up from the table
	h.host.mu.Lock()
	h.host.deleteReply = func(n int, _ h6Del) int { return http.StatusBadGateway }
	h.host.mu.Unlock()
	h.stopWorker()
	if n := h.count(`SELECT count(*) FROM thread_deletions WHERE status = 'pending' AND step = 2 AND sealed_token IS NOT NULL`); n != 1 {
		t.Fatalf("the job in the table: %d pending at step 1 with a sealed credential", n)
	}
	h.host.mu.Lock()
	h.host.deleteReply = nil
	h.host.mu.Unlock()
	h.startWorker() // a fresh pool, a fresh worker with no memory of the credential: the sealed one in the table is used
	// (not asked through the API: a request of the member would hand the job a credential too)
	eventually(t, "the job to finish", func() bool { return h.count(`SELECT count(*) FROM thread_deletions WHERE status = 'done'`) == 1 })
	for _, d := range h.host.delCalls() {
		if d.Thread != thread || d.Auth != "Bearer "+h.tokens["bob"] {
			t.Fatalf("a call to idp-host that is not the member's: %+v", d)
		}
	}
	if n := h.count(`SELECT count(*) FROM thread_deletions WHERE status = 'done' AND step = 3 AND sealed_token IS NULL AND attempts >= 2`); n != 1 {
		t.Fatalf("the finished job should have retried and dropped the credential")
	}
}

// The member's session has ended before the job could call idp-host: the job waits and says so; the member's next request gives it a
// fresh credential and it finishes. The cleanup of this workspace does not run before idp-host has deleted.
func TestH6DeletionWaitsForTheMembersSession(t *testing.T) {
	h := newH6(t)
	h.setup()
	thread, run := h.ask("bob", "", "question")
	bobToken := h.tokens["bob"] // read here: the fake idp-host answers on its own goroutines
	h.host.deleteReply = func(n int, d h6Del) int {
		if d.Auth == "Bearer "+bobToken {
			return http.StatusUnauthorized
		}
		return http.StatusNoContent
	}
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	// the stored credential is refused (the session ended): the job waits and says so, and drops the refused credential
	eventually(t, "awaiting_session", func() bool {
		return h.count(`SELECT count(*) FROM thread_deletions WHERE state = 'awaiting_session' AND sealed_token IS NULL`) == 1
	})
	// the local cleanup does not wait for idp-host: while the job waits for the session nothing of the conversation is visible here
	if n := h.count(`SELECT count(*) FROM inbox_items WHERE external_ref = $1`, "run:"+run); n != 0 {
		t.Fatalf("the conversation's item is still visible while the job waits for the session: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM action_invocations WHERE subject = 'bob' AND result->>'threadId' IS NOT NULL`); n != 0 {
		t.Fatalf("the invocation still names the thread")
	}
	if got := h.conversations("bob"); len(got) != 0 {
		t.Fatalf("listed: %v", got)
	}
	if n := h.count(`SELECT count(*) FROM thread_deletions WHERE step = 2 AND status = 'pending'`); n != 1 {
		t.Fatalf("the job should be at step 2 (cleaned, idp-host not yet)")
	}
	// a new session of the member (another token for the same subject): any request that lists the conversations hands it over
	fresh, err := identityToken("bob", h.tenantA, "ws-member")
	if err != nil {
		t.Fatal(err)
	}
	h.tokens["bob2"] = fresh
	h.must(200, "GET", "/v1/workspaces/us-ops/conversations", "bob2", nil)
	h.waitDeleted("bob2", thread)
	last := h.host.delCalls()[len(h.host.delCalls())-1]
	if last.Auth != "Bearer "+fresh {
		t.Fatalf("the job did not use the fresh credential: %+v", last)
	}
}

// The list leaves the thread out from the moment the member asks, and keeps it out.
func TestH6ConversationListExcludesTheDeletedThread(t *testing.T) {
	h := newH6(t)
	h.setup()
	t1, _ := h.ask("bob", "", "one")
	t2, _ := h.ask("bob", "", "two")
	h.ask("carol", "", "carol's")
	if got := h.conversations("bob"); len(got) != 2 {
		t.Fatalf("before: %v", got)
	}
	// no worker runs yet: the job is in the table and nothing else has happened
	h.openEraser()
	out := h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+t1, "bob", nil)
	if out["status"] != "deleting" || out["threadId"] != t1 {
		t.Fatalf("%v", out)
	}
	if got := h.conversations("bob"); len(got) != 1 || got[0] != t2 {
		t.Fatalf("the thread is still listed: %v", got)
	}
	if d := h.must(200, "GET", "/v1/workspaces/us-ops/conversations", "bob", nil)["deletions"].([]any); len(d) != 1 || d[0].(map[string]any)["threadId"] != t1 {
		t.Fatalf("deletions in progress: %v", d)
	}
	h.startWorker()
	h.waitDeleted("bob", t1)
	if got := h.conversations("bob"); len(got) != 1 || got[0] != t2 {
		t.Fatalf("after: %v", got)
	}
	if d := h.must(200, "GET", "/v1/workspaces/us-ops/conversations", "bob", nil)["deletions"].([]any); len(d) != 0 {
		t.Fatalf("deletions in progress after the end: %v", d)
	}
	// asking again is the same job
	if out := h.must(200, "DELETE", "/v1/workspaces/us-ops/conversations/"+t1, "bob", nil); out["status"] != "done" {
		t.Fatalf("%v", out)
	}
	if n := h.count(`SELECT count(*) FROM thread_deletions`); n != 1 {
		t.Fatalf("%d jobs", n)
	}
}

// Every step leaves nothing behind: the tombstones, idp-host's call, and the cleanup of each table.
func TestH6EachDeletionStepLeavesNothingBehind(t *testing.T) {
	h := newH6(t)
	h.setup()
	ctx := context.Background()
	t1, run1 := h.ask("bob", "", "deleted question "+h6Secret)
	_, run1b := h.ask("bob", t1, "second question in the same thread")
	t2, run2 := h.ask("bob", "", "kept question")
	_, carolRun := h.ask("carol", "", "carol's question")
	eventually(t, "the run items", func() bool { return len(h.inboxFor("bob")) == 3 })
	items := h.inboxFor("bob")
	var item1 string
	for _, it := range items {
		if it["externalRef"] == "run:"+run1 {
			item1 = it["itemId"].(string)
		}
	}
	h.must(200, "POST", "/v1/workspaces/us-ops/inbox/"+item1+"/marks", "bob", map[string]any{"read": true, "archived": true})
	h.must(200, "PUT", "/v1/workspaces/us-ops/context", "bob", map[string]any{"thread": t1, "itemId": item1, "entities": []any{}})
	// the files are delivered while their runs go on: the follower has ended them already, so that mark is taken off for the delivery
	eventually(t, "the follower to end the runs", func() bool { return h.count(`SELECT count(*) FROM file_runs_ended`) >= 4 })
	h.exec(`DELETE FROM file_runs_ended`)
	f1, err := h.store.PutFile(ctx, h.tenantA, postgres.FileInput{WorkspaceID: h.workspaceID(), Owner: "bob", Name: "answer.txt", MediaType: "text/plain", Source: "run:" + run1, Content: []byte(h6Secret), Retention: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.PutFile(ctx, h.tenantA, postgres.FileInput{WorkspaceID: h.workspaceID(), Owner: "bob", Name: "kept.txt", MediaType: "text/plain", Source: "run:" + run2, Content: []byte("kept"), Retention: time.Hour}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{run1, run1b, run2} {
		// the use of a ticket (the follower has already ended these runs, so the use is written the way SpendTicket does)
		h.exec(`INSERT INTO file_ticket_uses (tenant_id, jti, run, uses, expires_at) VALUES ($1::uuid, $2, $3, 1, now() + interval '1 hour')`, h.tenantA, "jti-"+r, r)
	}
	if h.blobs.count() != 2 {
		t.Fatalf("objects before: %d", h.blobs.count())
	}
	// an item another producer put for the run (not the follower's) goes too, whoever it is assigned to
	h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "approval:" + run1, "kind": "approval", "title": "Approve the run",
		"ref": map[string]any{"system": "host", "kind": "run", "id": run1}, "assignees": map[string]any{"roles": []string{"approver"}}})
	h.exec(`DELETE FROM file_runs_ended`) // the follower ended these runs already; the cleanup must do it for the deleted ones itself
	// the object store is down: the file rows are gone for good in the cleanup's transaction (a row never names a missing object), the
	// objects are deleted after it commits, and the job tries again; idp-host is not asked before the local side is done
	h.blobs.failDelete = true
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+t1, "bob", nil)
	eventually(t, "the failed object delete", func() bool {
		return h.count(`SELECT count(*) FROM thread_deletions WHERE step = 1 AND status = 'pending' AND attempts >= 1`) == 1
	})
	if n := h.count(`SELECT count(*) FROM member_files WHERE id = $1::uuid`, f1.ID); n != 0 {
		t.Fatalf("the file row stayed")
	}
	if h.blobs.count() != 2 || h.count(`SELECT count(*) FROM file_object_tombstones`) != 1 {
		t.Fatalf("the object waits for its delete: %d objects, %d tombstones", h.blobs.count(), h.count(`SELECT count(*) FROM file_object_tombstones`))
	}
	if n := h.count(`SELECT count(*) FROM inbox_items WHERE external_ref = $1`, "run:"+run1); n != 0 {
		t.Fatalf("the cleanup's transaction did not commit")
	}
	if len(h.host.delCalls()) != 0 {
		t.Fatalf("idp-host was asked before the local cleanup was done")
	}
	h.blobs.mu.Lock()
	h.blobs.failDelete = false
	h.blobs.mu.Unlock()
	h.waitDeleted("bob", t1)

	// step 1: a tombstone for every run of the thread, none for the others
	if n := h.count(`SELECT count(*) FROM run_tombstones WHERE run = ANY($1) AND thread_id = $2 AND kind = 'deletion'`, []string{run1, run1b}, t1); n != 2 {
		t.Fatalf("tombstones: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM run_tombstones WHERE run = ANY($1)`, []string{run2, carolRun}); n != 0 {
		t.Fatalf("tombstones of other conversations: %d", n)
	}
	// step 2: one call to idp-host, with the member's token
	if c := h.host.delCalls(); len(c) != 1 || c[0].Thread != t1 || c[0].Auth != "Bearer "+h.tokens["bob"] {
		t.Fatalf("calls to idp-host: %+v", c)
	}
	// step 3: nothing of the conversation is left here
	refs, runs1 := []string{"run:" + run1, "run:" + run1b}, []string{run1, run1b}
	for _, c := range []struct {
		name, q string
		arg     any
	}{
		{"inbox items", `SELECT count(*) FROM inbox_items WHERE external_ref = ANY($1)`, refs},
		{"another producer's item", `SELECT count(*) FROM inbox_items WHERE external_ref = $1`, "approval:" + run1},
		{"inbox marks", `SELECT count(*) FROM inbox_marks WHERE item_id = $1::uuid`, item1},
		{"work contexts", `SELECT count(*) FROM work_contexts WHERE subject = 'bob' AND context->>'thread' = $1`, t1},
		{"files", `SELECT count(*) FROM member_files WHERE source = ANY($1)`, refs},
		{"file ticket uses", `SELECT count(*) FROM file_ticket_uses WHERE run = ANY($1)`, runs1},
	} {
		if n := h.count(c.q, c.arg); n != 0 {
			t.Errorf("%s left behind: %d", c.name, n)
		}
	}
	if n := h.count(`SELECT count(*) FROM file_object_tombstones`); n != 0 {
		t.Errorf("object tombstones left: %d", n)
	}
	if h.blobs.count() != 1 {
		t.Errorf("objects after: %d (the other conversation's file stays, this one's goes)", h.blobs.count())
	}
	if res := h.sql(`SELECT result::text FROM action_invocations WHERE subject = 'bob' AND status = 'succeeded' AND target->>'kind' = 'host.run' AND created_at < now() ORDER BY created_at LIMIT 2`); len(res) != 2 || res[0] != `{"erased": true}` || res[1] != `{"erased": true}` {
		t.Errorf("the thread's invocations: %v", res)
	}
	if n := h.count(`SELECT count(*) FROM action_invocations WHERE subject = 'bob'`); n != 3 {
		t.Errorf("the invocation rows are kept: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM file_ticket_uses WHERE run = $1`, run2); n != 1 {
		t.Errorf("the other conversation's ticket use was removed")
	}
	if n := h.count(`SELECT count(*) FROM file_runs_ended WHERE run = ANY($1)`, []string{run1, run1b}); n != 2 {
		t.Errorf("the deleted runs are marked as ended for tickets: %d", n)
	}
	// the other conversations are untouched
	if got := h.conversations("bob"); len(got) != 1 || got[0] != t2 {
		t.Errorf("bob's conversations: %v", got)
	}
	if n := len(h.inboxFor("bob")); n != 1 {
		t.Errorf("bob's inbox: %d items", n)
	}
	if n := len(h.inboxFor("carol")); n != 1 {
		t.Errorf("carol's inbox: %d items", n)
	}
	if n := h.count(`SELECT count(*) FROM action_invocations WHERE result::text LIKE '%' || $1 || '%'`, h6Secret); n != 0 {
		t.Errorf("the secret is still in the invocations")
	}
}

func (h *h6) workspaceID() string {
	return h.sql(`SELECT id::text FROM workspaces WHERE name = 'us-ops'`)[0]
}

// Another member's conversation, another tenant's, an unknown one: 404 for all, and nothing is started.
func TestH6CrossMemberAndCrossTenantGet404(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.startWorker()
	thread, run := h.ask("bob", "", "bob's question")
	for who, want := range map[string]int{"carol": 404, "dan": 404, "erin": 404, "alice": 404} {
		st, out := h.call("DELETE", "/v1/workspaces/us-ops/conversations/"+thread, who, nil)
		if st != want || (st == 404 && code(out) != "NOT_FOUND") {
			t.Errorf("%s deleting bob's conversation: %d %v", who, st, out)
		}
		if st, _ := h.call("GET", "/v1/workspaces/us-ops/conversations/"+thread+"/deletion", who, nil); st != 404 {
			t.Errorf("%s reading the status: %d", who, st)
		}
	}
	h.must(404, "DELETE", "/v1/workspaces/us-ops/conversations/thr_unknown", "bob", nil)
	h.must(404, "DELETE", "/v1/workspaces/us-ops/conversations/bad%20id", "bob", nil)
	if n := h.count(`SELECT count(*) FROM thread_deletions`); n != 0 {
		t.Fatalf("jobs were made: %d", n)
	}
	if len(h.host.delCalls()) != 0 {
		t.Fatalf("idp-host was called")
	}
	// after bob has deleted it: bob gets 410 everywhere, the others still 404 (they learn nothing)
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	h.waitDeleted("bob", thread)
	for _, p := range []string{"/v1/workspaces/us-ops/threads/" + thread + "/messages", "/v1/workspaces/us-ops/threads/" + thread + "/runs", "/v1/workspaces/us-ops/runs/" + run, "/v1/workspaces/us-ops/runs/" + run + "/events"} {
		if st, out := h.call("GET", p, "bob", nil); st != 410 || code(out) != "GONE" {
			t.Errorf("bob %s: %d %v", p, st, out)
		}
		if st, _ := h.call("GET", p, "carol", nil); st != 404 {
			t.Errorf("carol %s: %d", p, st)
		}
	}
	// a tab that still holds the id: continuing it is 410, and idp-host is not asked
	before := len(h.host.runThread)
	if st, out := h.call("POST", "/v1/workspaces/us-ops/actions/invoke", "bob", map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": "again"}, "threadId": thread}); st != 410 || code(out) != "GONE" {
		t.Errorf("continuing a deleted thread: %d %v", st, out)
	}
	if len(h.host.runThread) != before {
		t.Errorf("idp-host got a run for a deleted thread")
	}
}

// The erasure of a subject: request, four eyes, self-erasure, idempotency, concurrency, tenants.
func TestH6ErasureLifecycle(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.startWorker()
	body := map[string]any{"subject": h6Subject, "reason": "the member left, request 123"}
	key := func(s string) []string { return []string{"Idempotency-Key", s} }

	t.Run("roles-and-key", func(t *testing.T) {
		h.must(403, "POST", "/api/v1/erasures", "alice", body, key("key-alice-0001")...) // an administrator is not an eraser
		h.must(403, "POST", "/api/v1/erasures", "bob", body, key("key-bob-000001")...)
		h.must(403, "POST", "/api/v1/erasures", "svc-eer", body, key("key-svc-000001")...)
		h.must(422, "POST", "/api/v1/erasures", "era1", body) // no Idempotency-Key
		h.must(422, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": h6Subject, "reason": ""}, key("key-era1-0001")...)
		h.must(422, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": "", "reason": "x"}, key("key-era1-0002")...)
		h.must(400, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": h6Subject, "reason": "x", "extra": 1}, key("key-era1-0003")...)
		if n := h.count(`SELECT count(*) FROM erasures`); n != 0 {
			t.Fatalf("a refused request left a row: %d", n)
		}
	})
	var id string
	t.Run("new-existing-idempotent", func(t *testing.T) {
		out := h.must(201, "POST", "/api/v1/erasures", "era1", body, key("key-era1-0010")...)
		id = out["erasureId"].(string)
		if out["status"] != "awaiting_approval" || out["requestedBy"] != "era1" || out["reasonSha256"] == "" || out["approvedBy"] != nil {
			t.Fatalf("%v", out)
		}
		for _, dom := range postgres.ErasureDomains {
			if out["domains"].(map[string]any)[dom].(map[string]any)["status"] != "pending" {
				t.Fatalf("domain %s: %v", dom, out["domains"])
			}
		}
		if again := h.must(200, "POST", "/api/v1/erasures", "era1", body, key("key-era1-0010")...); again["erasureId"] != id {
			t.Fatalf("the same key: %v", again)
		}
		if other := h.must(200, "POST", "/api/v1/erasures", "era2", body, key("key-era2-0010")...); other["erasureId"] != id {
			t.Fatalf("the same subject from another eraser is the same erasure: %v", other)
		}
		if other := h.must(200, "POST", "/api/v1/erasures", "era1", body, key("key-era1-0011")...); other["erasureId"] != id {
			t.Fatalf("the same subject with another key: %v", other)
		}
		h.must(409, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": "someone-else", "reason": "r"}, key("key-era1-0010")...) // that key was another request
		if n := h.count(`SELECT count(*) FROM erasures`); n != 1 {
			t.Fatalf("%d erasures", n)
		}
		// the erasure takes no effect before it is approved
		if st := h.must(200, "GET", "/api/v1/erasures/"+id, "era2", nil)["status"]; st != "awaiting_approval" {
			t.Fatalf("%v", st)
		}
	})
	t.Run("self-erasure", func(t *testing.T) {
		h.must(409, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": "era1", "reason": "myself"}, key("key-era1-0020")...)
		if n := h.count(`SELECT count(*) FROM erasures WHERE requested_by = 'era1' AND approved_by IS NULL AND status = 'awaiting_approval'`); n != 1 {
			t.Fatalf("a self-erasure left a row: %d", n)
		}
	})
	t.Run("the-subject-cannot-approve-their-own-erasure", func(t *testing.T) {
		out := h.must(201, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": "era2", "reason": "leaving"}, key("key-era1-0030")...)
		h.must(409, "POST", "/api/v1/erasures/"+out["erasureId"].(string)+"/approve", "era2", nil)
		if st := h.must(200, "GET", "/api/v1/erasures/"+out["erasureId"].(string), "era1", nil)["status"]; st != "awaiting_approval" {
			t.Fatalf("%v", st)
		}
	})
	t.Run("four-eyes", func(t *testing.T) {
		h.must(409, "POST", "/api/v1/erasures/"+id+"/approve", "era1", nil) // the requester
		h.must(403, "POST", "/api/v1/erasures/"+id+"/approve", "alice", nil)
		h.must(404, "POST", "/api/v1/erasures/"+postgres.NewUUID()+"/approve", "era2", nil)
		h.must(404, "POST", "/api/v1/erasures/"+id+"/approve", "erb", nil) // another tenant
		h.must(404, "GET", "/api/v1/erasures/"+id, "erb", nil)
		if st := h.must(200, "GET", "/api/v1/erasures/"+id, "era1", nil)["status"]; st != "awaiting_approval" {
			t.Fatalf("a refused approval changed the erasure: %v", st)
		}
		out := h.must(200, "POST", "/api/v1/erasures/"+id+"/approve", "era2", nil)
		if out["approvedBy"] != "era2" || out["status"] == "awaiting_approval" {
			t.Fatalf("%v", out)
		}
		again := h.must(200, "POST", "/api/v1/erasures/"+id+"/approve", "era2", nil)
		if again["erasureId"] != id {
			t.Fatalf("%v", again)
		}
		eventually(t, "the erasure to be verified", func() bool {
			return h.must(200, "GET", "/api/v1/erasures/"+id, "era1", nil)["status"] == "verified"
		})
		done := h.must(200, "GET", "/api/v1/erasures/"+id, "era1", nil)
		for dom, v := range done["domains"].(map[string]any) {
			if v.(map[string]any)["status"] != "done" {
				t.Errorf("domain %s: %v", dom, v)
			}
		}
		// the record is kept: its subject is an HMAC, and no plain name is anywhere in it
		if n := h.count(`SELECT count(*) FROM erasures WHERE subject_sealed IS NULL AND length(subject_hmac) = 64 AND verified_at IS NOT NULL AND approved_by = 'era2' AND requested_by = 'era1'`); n != 1 {
			t.Fatalf("the kept record")
		}
		if n := h.count(`SELECT count(*) FROM erasures x WHERE strpos(x::text, $1) > 0`, h6Subject); n != 0 {
			t.Fatalf("the erased subject is in the erasure record")
		}
		if list := h.must(200, "GET", "/api/v1/erasures", "era1", nil)["erasures"].([]any); len(list) != 2 {
			t.Fatalf("%v", list)
		}
		if list := h.must(200, "GET", "/api/v1/erasures", "erb", nil)["erasures"].([]any); len(list) != 0 {
			t.Fatalf("another tenant's list: %v", list)
		}
	})
	t.Run("an-erased-subject-starts-nothing", func(t *testing.T) {
		if st, out := h.call("POST", "/v1/workspaces/us-ops/actions/invoke", h6Subject, map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": "hello"}}); st != 409 || code(out) != "SUBJECT_ERASED" {
			t.Fatalf("%d %v", st, out)
		}
	})
	t.Run("one-key-many-subjects-is-one-request", func(t *testing.T) {
		var wg sync.WaitGroup
		got := make([]int, 6)
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				raw, _ := json.Marshal(map[string]any{"subject": fmt.Sprintf("keyed-%d", i), "reason": "race"})
				req, _ := http.NewRequest("POST", h.api.URL+"/api/v1/erasures", bytes.NewReader(raw))
				req.Header.Set("Authorization", "Bearer "+h.tokens["era1"])
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "key-shared-0001")
				if resp, err := http.DefaultClient.Do(req); err == nil {
					got[i] = resp.StatusCode
					resp.Body.Close()
				}
			}()
		}
		wg.Wait()
		created := 0
		for _, st := range got {
			if st == 201 {
				created++
			} else if st != 409 {
				t.Errorf("status %d", st)
			}
		}
		if n := h.count(`SELECT count(*) FROM erasures WHERE idem_key = 'key-shared-0001'`); created != 1 || n != 1 {
			t.Errorf("%d created, %d rows for one key", created, n)
		}
	})
	t.Run("two-concurrent-requests-make-one-erasure", func(t *testing.T) {
		var wg sync.WaitGroup
		got := make([]int, 8)
		ids := make([]string, 8)
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				raw, _ := json.Marshal(map[string]any{"subject": "racer-1", "reason": "race"})
				req, _ := http.NewRequest("POST", h.api.URL+"/api/v1/erasures", bytes.NewReader(raw))
				req.Header.Set("Authorization", "Bearer "+h.tokens["era1"])
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", fmt.Sprintf("key-race-%04d", i))
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				var out map[string]any
				_ = json.Unmarshal(b, &out)
				got[i], ids[i] = resp.StatusCode, fmt.Sprint(out["erasureId"])
			}()
		}
		wg.Wait()
		created := 0
		for i, st := range got {
			switch st {
			case 201:
				created++
			case 200:
			default:
				t.Errorf("request %d: %d", i, st)
			}
			if ids[i] != ids[0] {
				t.Errorf("different erasures: %v", ids)
			}
		}
		if created != 1 {
			t.Errorf("%d requests created an erasure", created)
		}
		if n := h.count(`SELECT count(*) FROM erasures WHERE tenant_id = $1::uuid AND status = 'awaiting_approval' AND idem_key LIKE 'key-race-%'`, h.tenantA); n != 1 {
			t.Errorf("%d awaiting erasures", n)
		}
	})
}

// A subject's erasure takes their content out of every table: a scan of the whole database for their id and for a phrase finds nothing
// except the erasure record (which holds an HMAC). Someone else's rows with the same shape stay.
func TestH6SubjectErasureLeavesNothingInAnyTable(t *testing.T) {
	h := newH6(t)
	h.setup()
	ctx := context.Background()
	zed := h6Subject
	// the subject's conversation, with the phrase in the question and so in the answer the run item carries
	// the question comes with a file whose name holds the phrase: what the workspace remembers of what it sent with the run (D41)
	h.installOffice()
	fz, _ := h.upload(zed, "zed-"+h6Secret+".txt")
	zt, zrun := h.askWith(zed, "", "my question: "+h6Secret, fz)
	h.ask("carol", "", "carol keeps this question")
	eventually(t, "the run items", func() bool { return len(h.inboxFor(zed)) == 1 && len(h.inboxFor("carol")) == 1 })
	// a webhook action whose answer comes back with the phrase, and one invocation that failed with a message that names it
	hold := h.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", zed, map[string]any{"app": "orders", "action": "order.hold", "input": map[string]any{"orderId": "1001", "reason": h6Secret}})
	h.exec(`UPDATE action_invocations SET status = 'failed', result = NULL, error = jsonb_build_object('code', 'TARGET_REJECTED', 'message', 'webhook said: ' || $2::text) WHERE id = $1::uuid`, hold["invocationId"], h6Secret)
	h.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", zed, map[string]any{"app": "orders", "action": "order.hold", "input": map[string]any{"orderId": "1002", "reason": "second"}})
	// items from producers: one only the subject's, with a resolution note, one shared with carol
	solo := h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "approval:1", "kind": "approval", "title": "Approve " + h6Secret, "summary": "summary " + h6Secret,
		"ref": map[string]any{"system": "eer", "kind": "execution", "id": "e1"}, "assignees": map[string]any{"subjects": []string{zed}}})
	h.must(200, "POST", "/v1/workspaces/us-ops/inbox/close", "svc-eer", map[string]any{"itemId": solo["itemId"], "status": "resolved", "outcome": "approved", "note": "note " + h6Secret})
	shared := h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "task:1", "kind": "task", "title": "Shared review",
		"ref": map[string]any{"system": "external", "kind": "task", "id": "t1"}, "assignees": map[string]any{"subjects": []string{zed, "carol"}}})
	h.must(200, "POST", "/v1/workspaces/us-ops/inbox/"+solo["itemId"].(string)+"/marks", zed, map[string]any{"read": true})
	h.must(200, "POST", "/v1/workspaces/us-ops/inbox/"+shared["itemId"].(string)+"/marks", zed, map[string]any{"archived": true})
	h.must(200, "PUT", "/v1/workspaces/us-ops/context", zed, map[string]any{"thread": zt, "entities": []any{map[string]any{"type": "order", "id": "1001"}}})
	if _, err := h.store.PutFile(ctx, h.tenantA, postgres.FileInput{WorkspaceID: h.workspaceID(), Owner: zed, Name: "zed-file.txt", MediaType: "text/plain", Source: "upload", Content: []byte(h6Secret), Retention: time.Hour}); err != nil {
		t.Fatal(err)
	}
	h.exec(`INSERT INTO connection_pending (tenant_id, subject, state_hash, connection, reviewer, return_path, expires_at) VALUES ($1::uuid, $2, $3, 'github', false, '/connections', now() + interval '1 hour')`, h.tenantA, zed, strings.Repeat("a", 64))
	// D129 to D131: their consent to scheduled runs and one they did not finish, a schedule that says the phrase, a firing that ran and one that waits
	limits := postgres.DefaultScheduleLimits
	if _, err := h.store.StoreGrant(ctx, h.tenantA, zed, postgres.NewGrant{TokenSubject: "sub-" + zed, SID: "sid-" + zed, Sealed: []byte("sealed"), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutPendingGrant(ctx, h.tenantA, zed, postgres.PendingGrant{StateHash: strings.Repeat("b", 64), Verifier: []byte("sealed too"), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		sc, _, err := h.store.CreateSchedule(ctx, h.tenantA, postgres.NewSchedule{WorkspaceID: h.workspaceID(), Subject: zed, App: "orders", Action: "order.review", Name: "of " + zed + " " + h6Secret,
			Input: json.RawMessage(`{"message":"` + h6Secret + `"}`), Rule: daily("12:00"), Request: strings.Repeat("0", 64)}, limits)
		if err != nil {
			t.Fatal(err)
		}
		fired, _, err := h.store.RunSchedule(ctx, h.tenantA, h.workspaceID(), zed, sc.ID, "", "", limits)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			h.exec(`UPDATE schedule_firings SET status = 'done', started_at = now(), ended_at = now() WHERE id = $1::uuid`, fired.ID)
		}
	}
	if _, err := h.store.HoldSchedules(ctx, h.tenantA, zed, true, "alice"); err != nil { // the audit of that names the member in its detail
		t.Fatal(err)
	}
	// the account is deactivated first (runbook step 0): the membership goes, and the audit of that names the member in its detail
	h.must(204, "DELETE", "/api/v1/workspaces/us-ops/members/"+zed, "alice", nil)
	if n := h.count(`SELECT count(*) FROM audit_events WHERE action IN ('member.put', 'member.remove') AND detail->>'subject' = $1`, zed); n != 2 {
		t.Fatalf("the audit before: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM run_files WHERE run = $1 AND strpos(name, $2) > 0`, zrun, h6Secret); n != 1 {
		t.Fatalf("the run's file row before the erasure: %d", n)
	}
	// the control: the scan does see them before
	if hits := h.scan(zed, h6Secret); len(hits) < 8 || strings.Count(fmt.Sprint(hits), "schedule") < 6 {
		t.Fatalf("the scan sees too little before the erasure: %v", hits)
	}
	h.openEraser()
	h.er.RevokeGrant = func(ctx context.Context, tenant, subject string) error { // the identity provider takes it back
		row, err := h.store.ScheduleGrant(ctx, tenant, subject)
		if err != nil || len(row.Revoke) != 1 || string(row.Revoke[0].Sealed) != "sealed" {
			return fmt.Errorf("what is to be revoked: %+v %w", row, err)
		}
		return h.store.Revoked(ctx, tenant, subject, row.Revoke[0])
	}
	h.startWorker()
	out := h.must(201, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": zed, "reason": "left the company"}, "Idempotency-Key", "key-scan-000001")
	id := out["erasureId"].(string)
	h.must(200, "POST", "/api/v1/erasures/"+id+"/approve", "era2", nil)
	eventually(t, "verified", func() bool { return h.must(200, "GET", "/api/v1/erasures/"+id, "era1", nil)["status"] == "verified" })

	if hits := h.scan(zed, h6Secret); len(hits) != 0 {
		t.Fatalf("what is left of the subject and the phrase: %v", hits)
	}
	if n := h.count(`SELECT count(*) FROM run_files WHERE run = $1`, zrun); n != 0 {
		t.Fatalf("the erased subject's run still has file rows: %d", n)
	}
	// the record of the processing is kept and names neither
	if n := h.count(`SELECT count(*) FROM erasures x WHERE strpos(x::text, $1) > 0 OR strpos(x::text, $2) > 0`, zed, h6Secret); n != 0 {
		t.Fatalf("the erasure record holds the subject or the phrase")
	}
	if h.blobs.count() != 0 {
		t.Fatalf("objects left: %d", h.blobs.count())
	}
	// scrubbed, not deleted: the rows other people read stay and say what happened
	marker := postgres.ErasedMarker(id)
	if n := h.count(`SELECT count(*) FROM action_invocations WHERE subject = $1 AND input_digest = 'erased' AND idempotency_key IS NULL`, marker); n != 3 {
		t.Errorf("invocation rows under the marker: %d", n)
	}
	if res := h.sql(`SELECT error::text FROM action_invocations WHERE id = $1::uuid`, hold["invocationId"]); !strings.Contains(res[0], "[erased]") || strings.Contains(res[0], "webhook said") {
		t.Errorf("the failed invocation's message: %v", res)
	}
	if res := h.sql(`SELECT assignee_subjects::text || '/' || title FROM inbox_items WHERE id = $1::uuid`, solo["itemId"]); res[0] != "{"+marker+"}/[erased]" {
		t.Errorf("the solo item: %v", res)
	}
	if res := h.sql(`SELECT assignee_subjects::text || '/' || title FROM inbox_items WHERE id = $1::uuid`, shared["itemId"]); res[0] != "{"+marker+",carol}/Shared review" {
		t.Errorf("the shared item: %v", res)
	}
	if res := h.sql(`SELECT detail::text FROM audit_events WHERE action = 'member.remove'`); !strings.Contains(res[0], marker) {
		t.Errorf("the audit detail: %v", res)
	}
	// carol's content is untouched
	if items := h.inboxFor("carol"); len(items) != 2 || !strings.Contains(fmt.Sprint(items), "carol keeps this question") {
		t.Errorf("carol's inbox: %v", items)
	}
	if n := h.count(`SELECT count(*) FROM action_invocations WHERE subject = 'carol'`); n != 1 {
		t.Errorf("carol's invocations: %d", n)
	}
}

// scan looks for every needle in every table of the database, row by row as text; it names the tables that hold one. The erasure record
// is excluded (it holds an HMAC, and a test of its own looks in it).
func (h *h6) scan(needles ...string) []string {
	h.t.Helper()
	var hits []string
	for _, tbl := range h.sql(`SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE' AND table_name <> 'erasures' ORDER BY 1`) {
		for _, n := range needles {
			if c := h.count(`SELECT count(*) FROM "`+tbl+`" x WHERE strpos(x::text, $1) > 0`, n); c > 0 {
				hits = append(hits, fmt.Sprintf("%s has %d row(s) with %q", tbl, c, n))
			}
		}
	}
	return hits
}

// The app role gained nothing: it still cannot delete (or rewrite) what only the eraser role may, and the eraser role cannot do what the app role does.
func TestH6RolesStayApart(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.ask("bob", "", "q")
	ctx := context.Background()
	h.startWorker()
	appExec := func(q string, args ...any) error {
		return h.store.InTenant(ctx, h.tenantA, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, q, args...); return err })
	}
	eraserExec := func(q string, args ...any) error {
		return h.er.InTenant(ctx, h.tenantA, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, q, args...); return err })
	}
	mustDeny := func(who string, err error, q string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s was allowed %q: %v", who, q, err)
		}
	}
	for _, q := range []string{
		`DELETE FROM inbox_items`, `DELETE FROM work_contexts`, `DELETE FROM action_invocations`, `DELETE FROM audit_events`, `DELETE FROM thread_deletions`, `DELETE FROM run_tombstones`, `DELETE FROM erasures`, `DELETE FROM schedule_members`,
		`UPDATE action_invocations SET result = '{}'`, `UPDATE audit_events SET detail = '{}'`, `UPDATE thread_deletions SET step = 3`, `UPDATE erasures SET status = 'verified'`,
		`INSERT INTO run_tombstones (tenant_id, run, kind, ref) VALUES (current_tenant(), 'x', 'deletion', gen_random_uuid())`,
		`INSERT INTO thread_deletions (id, tenant_id, workspace_id, subject, thread_id) VALUES (gen_random_uuid(), current_tenant(), gen_random_uuid(), 's', 't')`,
	} {
		mustDeny("the app role", appExec(q), q)
	}
	for _, q := range []string{
		`SELECT 1 FROM workspace_members`, `SELECT 1 FROM app_releases`, `DELETE FROM action_invocations`, `DELETE FROM audit_events`, `DELETE FROM workspaces`, `DELETE FROM erasures`, `DELETE FROM run_tombstones`,
		`UPDATE schedules SET spec = '{}'`, `UPDATE schedule_firings SET call = '{}'`, `UPDATE schedule_members SET held = false`, `INSERT INTO schedule_firings (id) VALUES (gen_random_uuid())`,
		`UPDATE inbox_items SET kind = 'task'`, `UPDATE action_invocations SET status = 'failed'`, `UPDATE audit_events SET action = 'x'`, `UPDATE member_files SET name = 'x'`, `UPDATE erasures SET requested_by = 'x'`, `UPDATE erasures SET subject_hmac = 'x'`, `UPDATE erasures SET reason_sha256 = 'x'`, `UPDATE erasures SET idem_key = 'x'`, `INSERT INTO inbox_items (id) VALUES (gen_random_uuid())`,
	} {
		mustDeny("the eraser role", eraserExec(q), q)
	}
	// the two logins are not each other: the eraser pool refuses the app login, the app pool the eraser login, and neither the owner
	if _, err := postgres.OpenEraser(ctx, h.ownerURL, h.keys); err == nil {
		t.Error("the eraser pool accepted the superuser")
	}
	svc := strings.Replace(h.eraserURL, "idp_ws_it_eraser:it-eraser-password", "idp_ws_it_svc:it-service-password", 1)
	if _, err := postgres.OpenEraser(ctx, svc, h.keys); err == nil {
		t.Error("the eraser pool accepted the app login")
	}
	h.exec(`GRANT idp_ws_eraser TO idp_ws_it_svc`) // a login in both groups is refused by the eraser pool as well
	if _, err := postgres.OpenEraser(ctx, svc, h.keys); err == nil {
		t.Error("the eraser pool accepted a login that is also a member of the app role")
	}
	h.exec(`REVOKE idp_ws_eraser FROM idp_ws_it_svc`)
	if _, err := postgres.Open(ctx, h.eraserURL); err == nil {
		t.Error("the app pool accepted the eraser login")
	}
	// the eraser's rows are still tenant-bound: another tenant's context sees nothing
	n := 0
	_ = h.er.InTenant(ctx, h.tenantB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM action_invocations`).Scan(&n)
	})
	if n != 0 {
		t.Errorf("the eraser role saw another tenant's invocations: %d", n)
	}
}

func identityToken(sub, tenant string, roles ...string) (string, error) {
	return identity.DevToken([]byte(devSecret), profile, sub, tenant, roles, 2*time.Hour) // another lifetime: another token
}

// requestAndApprove makes an erasure of subject and approves it; it returns the erasure id.
func (h *h6) requestAndApprove(subject, key string) string {
	h.t.Helper()
	out := h.must(201, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": subject, "reason": "left the company"}, "Idempotency-Key", key)
	id := out["erasureId"].(string)
	h.must(200, "POST", "/api/v1/erasures/"+id+"/approve", "era2", nil)
	return id
}

func (h *h6) erasureStatus(id string) map[string]any {
	h.t.Helper()
	return h.must(200, "GET", "/api/v1/erasures/"+id, "era1", nil)
}

// Other members' rows that name the subject by id (an entity of another member's context, an item's entity, an assignee next to roles)
// are pseudonymized to the erasure marker, not deleted, and the erasure verifies. Others' content is otherwise kept; a free-text
// mention in it is declared as not covered.
func TestH6ErasurePseudonymizesReferencesInOthersRows(t *testing.T) {
	h := newH6(t)
	h.setup()
	zed := h6Subject
	h.must(200, "PUT", "/v1/workspaces/us-ops/context", "carol", map[string]any{"entities": []any{map[string]any{"type": "employee", "id": zed}, map[string]any{"type": "order", "id": "1001"}}})
	own := h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "task:ref", "kind": "task", "title": "Onboard " + zed + " keeps this free text", "summary": "carol's summary",
		"ref": map[string]any{"system": "external", "kind": "task", "id": "t9"}, "assignees": map[string]any{"subjects": []string{"carol"}}, "entities": []any{map[string]any{"type": "employee", "id": zed}}})
	// the subject plus a role: a shared item, whose content is not the subject's
	roles := h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "approval:roles", "kind": "approval", "title": "Roles item stays", "summary": "the approvers' summary",
		"ref": map[string]any{"system": "eer", "kind": "execution", "id": "e7"}, "assignees": map[string]any{"subjects": []string{zed}, "roles": []string{"approver"}}})
	// and one that is only the subject's
	solo := h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "approval:solo", "kind": "approval", "title": "Solo item goes", "summary": "zed's own",
		"ref": map[string]any{"system": "eer", "kind": "execution", "id": "e8"}, "assignees": map[string]any{"subjects": []string{zed}}})
	h.must(204, "DELETE", "/api/v1/workspaces/us-ops/members/"+zed, "alice", nil)
	h.startWorker()
	id := h.requestAndApprove(zed, "key-refs-000001")
	eventually(t, "verified", func() bool { return h.erasureStatus(id)["status"] == "verified" })
	marker := postgres.ErasedMarker(id)

	if res := h.sql(`SELECT context::text FROM work_contexts WHERE subject = 'carol'`); len(res) != 1 || strings.Contains(res[0], zed) || !strings.Contains(res[0], marker) || !strings.Contains(res[0], `"1001"`) {
		t.Errorf("carol's context: %v", res)
	}
	if res := h.sql(`SELECT entities::text FROM inbox_items WHERE id = $1::uuid`, own["itemId"]); strings.Contains(res[0], zed) || !strings.Contains(res[0], marker) {
		t.Errorf("the item's entities: %v", res)
	}
	if res := h.sql(`SELECT title FROM inbox_items WHERE id = $1::uuid`, own["itemId"]); !strings.Contains(res[0], "keeps this free text") {
		t.Errorf("another member's content was changed: %v", res)
	}
	if res := h.sql(`SELECT title || '/' || summary || '/' || assignee_subjects::text || '/' || assignee_roles::text FROM inbox_items WHERE id = $1::uuid`, roles["itemId"]); res[0] != "Roles item stays/the approvers' summary/{"+marker+"}/{approver}" {
		t.Errorf("the shared item: %v", res)
	}
	if res := h.sql(`SELECT title FROM inbox_items WHERE id = $1::uuid`, solo["itemId"]); res[0] != "[erased]" {
		t.Errorf("the solo item: %v", res)
	}
	done := h.erasureStatus(id)
	if d := done["domains"].(map[string]any)["references"].(map[string]any); d["status"] != "done" || d["rows"].(float64) < 2 {
		t.Errorf("the references domain: %v", d)
	}
}

// An erasure that cannot verify does not loop for ever: after five attempts it is failed for good, with the reason in its domains.
// The scan covers every table of the database (new ones too) and says loudly when it cannot read one.
func TestH6ErasureThatCannotVerifyEndsFailed(t *testing.T) {
	h := newH6(t)
	h.setup()
	zed := h6Subject
	// something the purge does not know and the verification does: a row of a table that is not on any list, naming the subject
	h.exec(`CREATE TABLE zz_leak (note text, tags text[], doc jsonb)`)
	h.exec(`GRANT SELECT ON zz_leak TO idp_ws_eraser`)
	h.exec(`INSERT INTO zz_leak VALUES ('x', ARRAY[$1::text], '{}')`, zed)
	h.exec(`INSERT INTO zz_leak VALUES ('y', '{}', jsonb_build_object('who', $1::text))`, zed)
	h.startWorker()
	id := h.requestAndApprove(zed, "key-fail-0000001")
	eventually(t, "failed for good", func() bool {
		st := h.erasureStatus(id)
		return st["status"] == "failed" && st["attempts"].(float64) >= 5
	})
	time.Sleep(400 * time.Millisecond) // many backoffs of the test's length: it must not go on
	st := h.erasureStatus(id)
	if st["status"] != "failed" || st["attempts"].(float64) != 5 {
		t.Fatalf("the erasure goes on: %v attempts %v", st["status"], st["attempts"])
	}
	v := st["domains"].(map[string]any)["verify"].(map[string]any)
	if v["status"] != "failed" || !strings.Contains(fmt.Sprint(v["error"]), "zz_leak") {
		t.Fatalf("the verification does not say where: %v", v)
	}
	if n := h.count(`SELECT count(*) FROM erasures WHERE id = $1::uuid AND subject_sealed IS NOT NULL`, id); n != 1 {
		t.Fatalf("a failed erasure keeps its sealed subject for the operator")
	}
}

func TestH6VerificationFailsLoudlyOnATableItCannotRead(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.exec(`CREATE TABLE zz_unreadable (note text)`) // no grant to the eraser role
	h.startWorker()
	id := h.requestAndApprove("someone-9", "key-read-0000001")
	eventually(t, "failed for good", func() bool {
		st := h.erasureStatus(id)
		return st["status"] == "failed" && st["attempts"].(float64) >= 5
	})
	v := h.erasureStatus(id)["domains"].(map[string]any)["verify"].(map[string]any)
	if !strings.Contains(fmt.Sprint(v["error"]), "zz_unreadable") {
		t.Fatalf("%v", v)
	}
}

// The credential held for a deletion: bound to its job and subject, not kept in memory once the job is finished anywhere, and a static
// service credential is never sealed into a row.
func TestH6SealedCredentialIsBoundToItsJobAndPruned(t *testing.T) {
	h := newH6(t)
	h.setup()
	t1, _ := h.ask("bob", "", "bob's")
	t2, _ := h.ask("carol", "", "carol's")
	h.host.deleteReply = func(int, h6Del) int { return http.StatusBadGateway } // both jobs stay pending
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+t1, "bob", nil)
	h.call("DELETE", "/v1/workspaces/us-ops/conversations/"+t2, "carol", nil)
	eventually(t, "both jobs tried", func() bool { return len(h.host.delCalls()) >= 2 })
	// the sealed credential of bob's job moved into carol's row: it must not open there
	h.stopWorker()
	h.exec(`UPDATE thread_deletions SET sealed_token = (SELECT sealed_token FROM thread_deletions WHERE subject = 'bob') WHERE subject = 'carol'`)
	h.host.mu.Lock()
	h.host.dels, h.host.deleteReply = nil, nil
	h.host.mu.Unlock()
	h.startWorker()
	eventually(t, "carol's job to wait", func() bool {
		return h.count(`SELECT count(*) FROM thread_deletions WHERE subject = 'carol' AND state = 'awaiting_session'`) == 1
	})
	for _, d := range h.host.delCalls() {
		if d.Thread == t2 {
			t.Fatalf("carol's thread was deleted with another job's credential: %+v", d)
		}
	}
	// memory: bob's job finishes in another process; this worker's copy of the credential goes
	h.must(200, "GET", "/v1/workspaces/us-ops/conversations/"+t1+"/deletion", "bob", nil)
	h.worker.Hold(h.sql(`SELECT id::text FROM thread_deletions WHERE subject = 'bob'`)[0], "a-token")
	h.exec(`UPDATE thread_deletions SET status = 'done', step = 3, sealed_token = NULL WHERE subject = 'bob'`)
	eventually(t, "the held credential to be pruned", func() bool { return h.worker.Held() == 0 })
}

func TestH6StaticCredentialIsNeverSealed(t *testing.T) {
	h := newH6(t)
	h.setup()
	thread, _ := h.ask("bob", "", "q")
	h.a.Dispatcher.Host = &dispatch.Downstream{Endpoint: h.host.srv.URL, Auth: dispatch.AuthStatic, Token: func() (string, error) { return "static-service-token", nil }}
	h.host.deleteReply = func(n int, _ h6Del) int {
		if n <= 2 {
			return http.StatusBadGateway
		}
		return http.StatusNoContent
	}
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	eventually(t, "two failed attempts", func() bool { return len(h.host.delCalls()) >= 2 })
	// while the job is pending: no credential in its row, none in memory
	if n := h.count(`SELECT count(*) FROM thread_deletions WHERE status = 'pending' AND sealed_token IS NULL`); n != 1 {
		t.Fatalf("the pending job row holds a sealed credential")
	}
	if h.worker.Held() != 0 {
		t.Fatalf("the worker holds a credential in memory")
	}
	h.waitDeleted("bob", thread)
	for _, d := range h.host.delCalls() {
		if d.Auth != "Bearer static-service-token" {
			t.Fatalf("calls: %+v", h.host.delCalls())
		}
	}
}

// One object the store refuses for good (an object lock) holds back nobody else: another member's deletion completes, an erasure of a
// subject with no files verifies, and the locked object keeps being retried by the sweep.
func TestH6ALockedObjectBlocksNobodyElse(t *testing.T) {
	h := newH6(t)
	h.setup()
	ctx := context.Background()
	t1, run1 := h.ask("bob", "", "bob's")
	t2, run2 := h.ask("carol", "", "carol's")
	eventually(t, "the follower to end the runs", func() bool { return h.count(`SELECT count(*) FROM file_runs_ended`) >= 2 })
	h.exec(`DELETE FROM file_runs_ended`) // the files are delivered while their runs go on
	for owner, run := range map[string]string{"bob": run1, "carol": run2} {
		if _, err := h.store.PutFile(ctx, h.tenantA, postgres.FileInput{WorkspaceID: h.workspaceID(), Owner: owner, Name: "answer.txt", MediaType: "text/plain", Source: "run:" + run, Content: []byte(owner), Retention: time.Hour}); err != nil {
			t.Fatal(err)
		}
	}
	bobKey := h.sql(`SELECT object_key FROM member_files WHERE owner = 'bob'`)[0]
	h.blobs.lock(bobKey)
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+t1, "bob", nil) // bob's own object cannot be deleted: his job waits, first
	eventually(t, "bob's object to be tried", func() bool { return h.blobs.attempts(bobKey) >= 1 })
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+t2, "carol", nil)
	h.waitDeleted("carol", t2) // not held back by bob's locked object
	id := h.requestAndApprove("nobody-with-files", "key-lock-0000001")
	eventually(t, "the erasure to verify", func() bool { return h.erasureStatus(id)["status"] == "verified" })
	// an object whose job is long gone (a tombstone with no one waiting for it) is deleted by the sweep
	_ = h.blobs.Put(ctx, "files/orphan/object", []byte("x"))
	h.exec(`INSERT INTO file_object_tombstones (tenant_id, object_key, ref) VALUES ($1::uuid, 'files/orphan/object', gen_random_uuid())`, h.tenantA)
	eventually(t, "the sweep to delete the orphan object", func() bool {
		return h.count(`SELECT count(*) FROM file_object_tombstones WHERE object_key = 'files/orphan/object'`) == 0
	})
	// the locked object is still named, still retried, and nothing else is waiting for it
	before := h.blobs.attempts(bobKey)
	eventually(t, "the sweep to retry the locked object", func() bool { return h.blobs.attempts(bobKey) > before })
	if n := h.count(`SELECT count(*) FROM file_object_tombstones`); n != 1 {
		t.Fatalf("tombstones: %d", n)
	}
	if h.deletionState("bob", t1) == "done" {
		t.Fatalf("bob's job finished although his object cannot be deleted")
	}
	h.blobs.unlock(bobKey)
	h.waitDeleted("bob", t1)
	if n := h.count(`SELECT count(*) FROM file_object_tombstones`); n != 0 || h.blobs.count() != 0 {
		t.Fatalf("after the lock is gone: %d tombstones, %d objects", n, h.blobs.count())
	}
}

// The references domain pseudonymizes only what names a person: assignees, the principal keys of an audit detail, entities of a person
// type. A subject id that is also an order number or a ref id leaves those alone, and the erasure verifies.
func TestH6ReferencesNameOnlyPersons(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.must(200, "PUT", "/v1/workspaces/us-ops/context", "carol", map[string]any{"entities": []any{map[string]any{"type": "order", "id": "1001"}, map[string]any{"type": "employee", "id": "1001"}}})
	ref := h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "task:order", "kind": "task", "title": "Order 1001",
		"ref": map[string]any{"system": "external", "kind": "order", "id": "1001"}, "assignees": map[string]any{"subjects": []string{"1001", "carol"}},
		"entities": []any{map[string]any{"type": "order", "id": "1001"}, map[string]any{"type": "user", "id": "1001"}}})
	h.exec(`INSERT INTO audit_events (tenant_id, subject, action, detail) VALUES ($1::uuid, 'alice', 'x.y', '{"by": "1001", "order": "1001", "nested": {"actor": "1001", "sku": "1001"}}')`, h.tenantA)
	h.startWorker()
	id := h.requestAndApprove("1001", "key-person-00001")
	eventually(t, "verified", func() bool { return h.erasureStatus(id)["status"] == "verified" })
	marker := postgres.ErasedMarker(id)
	if res := h.sql(`SELECT context::text FROM work_contexts WHERE subject = 'carol'`); !strings.Contains(res[0], `{"id": "1001", "type": "order"}`) || !strings.Contains(res[0], `{"id": "`+marker+`", "type": "employee"}`) {
		t.Errorf("carol's context: %v", res)
	}
	if res := h.sql(`SELECT ref::text FROM inbox_items WHERE id = $1::uuid`, ref["itemId"]); !strings.Contains(res[0], `"id": "1001"`) {
		t.Errorf("an unrelated ref id was rewritten: %v", res)
	}
	if res := h.sql(`SELECT entities::text FROM inbox_items WHERE id = $1::uuid`, ref["itemId"]); !strings.Contains(res[0], `{"id": "1001", "type": "order"}`) || !strings.Contains(res[0], `{"id": "`+marker+`", "type": "user"}`) {
		t.Errorf("the item's entities: %v", res)
	}
	if res := h.sql(`SELECT assignee_subjects::text FROM inbox_items WHERE id = $1::uuid`, ref["itemId"]); res[0] != "{"+marker+",carol}" {
		t.Errorf("assignees: %v", res)
	}
	if res := h.sql(`SELECT detail::text FROM audit_events WHERE action = 'x.y'`); !strings.Contains(res[0], `"by": "`+marker+`"`) || !strings.Contains(res[0], `"actor": "`+marker+`"`) || !strings.Contains(res[0], `"order": "1001"`) || !strings.Contains(res[0], `"sku": "1001"`) {
		t.Errorf("audit detail: %v", res)
	}
}

// The list of person types is configurable.
func TestH6PersonTypesAreConfigurable(t *testing.T) {
	h := newH6(t)
	h.personTypes = []string{"badge"}
	h.setup()
	h.must(200, "PUT", "/v1/workspaces/us-ops/context", "carol", map[string]any{"entities": []any{map[string]any{"type": "badge", "id": "1001"}, map[string]any{"type": "employee", "id": "1001"}}})
	h.startWorker()
	id := h.requestAndApprove("1001", "key-types-000001")
	eventually(t, "verified", func() bool { return h.erasureStatus(id)["status"] == "verified" })
	marker := postgres.ErasedMarker(id)
	if res := h.sql(`SELECT context::text FROM work_contexts WHERE subject = 'carol'`); !strings.Contains(res[0], `{"id": "`+marker+`", "type": "badge"}`) || !strings.Contains(res[0], `{"id": "1001", "type": "employee"}`) {
		t.Errorf("carol's context: %v", res)
	}
}

// A producer's payload is not scanned: an action whose input has a key equal to the subject does not stop the erasure from verifying.
func TestH6ProducerPayloadKeyDoesNotBlockVerification(t *testing.T) {
	h := newH6(t)
	h.setup()
	zed := h6Subject
	it := h.must(201, "POST", "/v1/workspaces/us-ops/inbox/items", "svc-eer", map[string]any{"externalRef": "task:payload", "kind": "task", "title": "Payload",
		"ref": map[string]any{"system": "external", "kind": "task", "id": "p1"}, "assignees": map[string]any{"subjects": []string{"carol"}},
		"actions": []any{map[string]any{"app": "orders", "action": "order.hold", "input": map[string]any{zed: "x", "reason": "keyed by " + zed}}}})
	h.startWorker()
	id := h.requestAndApprove(zed, "key-payload-00001")
	eventually(t, "verified", func() bool { return h.erasureStatus(id)["status"] == "verified" })
	if res := h.sql(`SELECT actions::text FROM inbox_items WHERE id = $1::uuid`, it["itemId"]); !strings.Contains(res[0], zed) {
		t.Errorf("another producer's payload was changed: %v", res)
	}
}

// failed is final. An erasure that is retrying is pending (with its attempts, and the reasons in its domains); a request for the same subject
// meanwhile returns it; after the terminal failure a new request makes a new erasure that takes over, and the old one's sealed subject goes.
func TestH6FailedIsTerminalAndANewRequestTakesOver(t *testing.T) {
	h := newH6(t)
	h.backoff = 250 * time.Millisecond
	h.setup()
	zed := h6Subject
	h.exec(`CREATE TABLE zz_leak (tags text[])`)
	h.exec(`GRANT SELECT ON zz_leak TO idp_ws_eraser`)
	h.exec(`INSERT INTO zz_leak VALUES (ARRAY[$1::text])`, zed)
	h.startWorker()
	id := h.requestAndApprove(zed, "key-term-0000001")
	asked := false
	eventually(t, "the erasure to fail for good", func() bool {
		st := h.erasureStatus(id)
		attempts := st["attempts"].(float64)
		if st["status"] == "failed" {
			if attempts < 5 {
				t.Fatalf("failed after only %v attempts: a retrying erasure is pending", attempts)
			}
			return true
		}
		if attempts >= 1 && attempts < 5 && !asked {
			if st["status"] != "pending" {
				t.Fatalf("a retrying erasure is %v, not pending", st["status"])
			}
			asked = true
			// while it retries, asking again returns it
			again := h.must(200, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": zed, "reason": "again"}, "Idempotency-Key", "key-term-0000002")
			if again["erasureId"] != id {
				t.Fatalf("a request while retrying made another erasure: %v", again)
			}
		}
		return false
	})
	if !asked {
		t.Fatal("never saw the erasure retrying")
	}
	// the cause is fixed; the subject is not blocked by the dead erasure
	h.exec(`DROP TABLE zz_leak`)
	out := h.must(201, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": zed, "reason": "second try"}, "Idempotency-Key", "key-term-0000003")
	id2 := out["erasureId"].(string)
	if id2 == id || out["status"] != "awaiting_approval" {
		t.Fatalf("%v", out)
	}
	// the old erasure is not given up by a request nobody approves
	if n := h.count(`SELECT count(*) FROM erasures WHERE id = $1::uuid AND subject_sealed IS NOT NULL AND status = 'failed'`, id); n != 1 {
		t.Fatalf("the dead erasure lost its sealed subject before the new one was approved")
	}
	h.must(200, "POST", "/api/v1/erasures/"+id2+"/approve", "era2", nil)
	if n := h.count(`SELECT count(*) FROM erasures WHERE id = $1::uuid AND subject_sealed IS NULL AND status = 'failed'`, id); n != 1 {
		t.Fatalf("the dead erasure keeps the sealed subject after the new one took over")
	}
	eventually(t, "the new erasure to verify", func() bool { return h.erasureStatus(id2)["status"] == "verified" })
	if st := h.erasureStatus(id)["status"]; st != "failed" {
		t.Fatalf("the old erasure is %v", st)
	}
	// and a request now returns the verified one
	if again := h.must(200, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": zed, "reason": "third"}, "Idempotency-Key", "key-term-0000004"); again["erasureId"] != id2 {
		t.Fatalf("%v", again)
	}
}

// An erasure that errors does not hold the worker: another tenant's erasure verifies meanwhile.
func TestH6OneFailingErasureDoesNotBlockAnotherTenant(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.exec(`CREATE TABLE zz_leak (tags text[])`)
	h.exec(`GRANT SELECT ON zz_leak TO idp_ws_eraser`)
	h.exec(`INSERT INTO zz_leak VALUES (ARRAY[$1::text])`, h6Subject)
	h.startWorker()
	a := h.requestAndApprove(h6Subject, "key-tenant-00001")
	out := h.must(201, "POST", "/api/v1/erasures", "erb", map[string]any{"subject": "someone-in-b", "reason": "left"}, "Idempotency-Key", "key-tenant-00002")
	b := out["erasureId"].(string)
	h.must(200, "POST", "/api/v1/erasures/"+b+"/approve", "erb2", nil)
	eventually(t, "tenant B's erasure to verify", func() bool { return h.must(200, "GET", "/api/v1/erasures/"+b, "erb", nil)["status"] == "verified" })
	eventually(t, "tenant A's erasure to fail for good", func() bool { return h.erasureStatus(a)["status"] == "failed" })
}

// A token that holds only ws-eraser reaches the erasure routes and nothing else: every other route of the router is 403.
func TestH6EraserOnlyTokenIsRefusedOnEveryOtherRoute(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.openEraser()
	routes := h.a.Routes()
	if len(routes) < 40 {
		t.Fatalf("only %d routes recorded", len(routes))
	}
	checked := 0
	for _, pattern := range routes {
		method, path, _ := strings.Cut(pattern, " ")
		if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/v1/") {
			continue // the shell's files and the open probes: no API, no data
		}
		if strings.HasPrefix(path, "/api/v1/erasures") {
			continue
		}
		for _, seg := range []string{"{ws}", "{id}", "{run}", "{call}", "{thread}", "{app}", "{name}", "{version}", "{subject}", "{doc}"} {
			path = strings.ReplaceAll(path, seg, "us-ops")
		}
		for strings.Contains(path, "{") {
			i, j := strings.Index(path, "{"), strings.Index(path, "}")
			path = path[:i] + "x" + path[j+1:]
		}
		checked++
		st, _ := h.call(method, path, "era1", map[string]any{})
		if st != 403 {
			t.Errorf("%s answered an eraser-only token with %d", pattern, st)
		}
	}
	if checked < 30 {
		t.Fatalf("checked only %d routes", checked)
	}
}

// Subjects that cannot be the subject of an erasure: 422.
func TestH6ReservedSubjectsAreRefused(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.openEraser()
	long := strings.Repeat("s", 513)
	for i, subject := range []string{"", "   ", "(none)", "erased-1a2b3c4d", "deleted-user", "has\x00control", "tab\tinside", "new\nline", long} {
		st, out := h.call("POST", "/api/v1/erasures", "era1", map[string]any{"subject": subject, "reason": "r"}, "Idempotency-Key", fmt.Sprintf("key-reserved-%04d", i))
		if st != 422 {
			t.Errorf("subject %q: %d %v", subject[:min(len(subject), 20)], st, out)
		}
	}
	if n := h.count(`SELECT count(*) FROM erasures`); n != 0 {
		t.Fatalf("%d erasures", n)
	}
	h.must(201, "POST", "/api/v1/erasures", "era1", map[string]any{"subject": strings.Repeat("s", 512), "reason": "r"}, "Idempotency-Key", "key-reserved-long2")
}

// The guard is about the Workspace's own roles: a token that holds ws-eraser and only roles the Workspace grants nothing to (the default
// realm roles of an identity provider) is an eraser's token; one that also holds a role the Workspace knows is not. The erasure paths are
// exactly /api/v1/erasures and what is under /api/v1/erasures/.
func TestH6EraserGuardIgnoresRolesTheWorkspaceDoesNotKnow(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.openEraser()
	tok, err := identityToken("era1", h.tenantA, "ws-eraser", "offline_access", "default-roles-idp")
	if err != nil {
		t.Fatal(err)
	}
	h.tokens["era-kc"] = tok
	for _, p := range []string{"/v1/me", "/v1/workspaces", "/api/v1/audit", "/api/v1/erasuresX", "/api/v1/erasures-x/1"} {
		if st, out := h.call("GET", p, "era-kc", nil); st != 403 {
			t.Errorf("GET %s with ws-eraser and default realm roles: %d %v", p, st, out)
		}
	}
	h.must(200, "GET", "/api/v1/erasures", "era-kc", nil)
	if st, _ := h.call("GET", "/api/v1/erasures/"+postgres.NewUUID(), "era-kc", nil); st != 404 {
		t.Errorf("an erasure path with the extra roles: %d", st)
	}
	// and a token that is also a member is not an eraser-only token
	both, _ := identityToken("bob", h.tenantA, "ws-eraser", "ws-member")
	h.tokens["bob-eraser"] = both
	h.must(200, "GET", "/v1/me", "bob-eraser", nil)
}

// Delivery against deletion (design 6.6, review M3): a file whose run was deleted, or has ended, after the ticket was spent and before the file is
// stored is refused and leaves nothing behind (no row in ListFiles, no object). Reproduced in order: the ticket is spent, the deletion's cleanup
// commits, then the delivery stores.
func TestH6DeliveryAfterTheRunWasDeletedStoresNothing(t *testing.T) {
	h := newH6(t)
	h.setup()
	ctx := context.Background()
	thread, run := h.ask("bob", "", "q")
	eventually(t, "the follower to end the run", func() bool { return h.count(`SELECT count(*) FROM file_runs_ended WHERE run = $1`, run) == 1 })
	h.exec(`DELETE FROM file_runs_ended`) // this scene is the window before the run ended
	if err := h.store.SpendTicket(ctx, h.tenantA, "jti-race", run, 1, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err) // the ticket is good: the run has not ended and was not deleted yet
	}
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	h.waitDeleted("bob", thread) // the cleanup commits here
	in := postgres.FileInput{WorkspaceID: h.workspaceID(), Owner: "bob", Name: "late.txt", MediaType: "text/plain", Source: "run:" + run, Content: []byte(h6Secret), Retention: time.Hour}
	objects := h.blobs.count()
	_, err := h.store.PutFile(ctx, h.tenantA, in)
	var se *postgres.Error
	if err == nil || !errors.As(err, &se) || (se.Code != "GONE" && se.Code != "TICKET_ENDED") {
		t.Fatalf("the delivery of a deleted run was accepted or failed oddly: %v", err)
	}
	if n := h.count(`SELECT count(*) FROM member_files WHERE source = $1`, "run:"+run); n != 0 {
		t.Fatalf("an orphan file stays after the conversation was deleted: %d", n)
	}
	if h.blobs.count() != objects {
		t.Fatalf("an object was left behind: %d", h.blobs.count()-objects)
	}
	files, _ := h.store.ListFiles(ctx, h.tenantA, h.workspaceID(), "bob", "", 0)
	if len(files) != 0 {
		t.Fatalf("listed: %v", files)
	}
}

// A run that has ended (and a run that is only tombstoned) takes no delivery either.
func TestH6DeliveryAfterTheRunEndedOrWasTombstonedIsRefused(t *testing.T) {
	h := newH6(t)
	h.setup()
	ctx := context.Background()
	_, run := h.ask("bob", "", "q")
	_, run2 := h.ask("bob", "", "q2")
	eventually(t, "the follower to end the runs", func() bool { return h.count(`SELECT count(*) FROM file_runs_ended`) == 2 })
	h.exec(`DELETE FROM file_runs_ended`)
	put := func(r string) error {
		_, err := h.store.PutFile(ctx, h.tenantA, postgres.FileInput{WorkspaceID: h.workspaceID(), Owner: "bob", Name: "x.txt", MediaType: "text/plain", Source: "run:" + r, Content: []byte("x"), Retention: time.Hour})
		return err
	}
	if err := put(run); err != nil {
		t.Fatalf("a run that is going on may deliver: %v", err)
	}
	h.exec(`INSERT INTO file_runs_ended (tenant_id, run, expires_at) VALUES ($1::uuid, $2, now() + interval '1 hour')`, h.tenantA, run)
	if err := put(run); err == nil || !strings.Contains(err.Error(), "TICKET_ENDED") {
		t.Fatalf("an ended run: %v", err)
	}
	h.exec(`INSERT INTO run_tombstones (tenant_id, run, kind, ref) VALUES ($1::uuid, $2, 'deletion', gen_random_uuid())`, h.tenantA, run2)
	if err := put(run2); err == nil || !strings.Contains(err.Error(), "GONE") {
		t.Fatalf("a tombstoned run: %v", err)
	}
	if n := h.count(`SELECT count(*) FROM member_files WHERE source = $1`, "run:"+run2); n != 0 {
		t.Fatalf("a file of a tombstoned run: %d", n)
	}
	// an upload is not a run's delivery: it is not held by any of this
	if _, err := h.store.PutFile(ctx, h.tenantA, postgres.FileInput{WorkspaceID: h.workspaceID(), Owner: "bob", Name: "u.txt", MediaType: "text/plain", Source: "upload", Content: []byte("u"), Retention: time.Hour}); err != nil {
		t.Fatal(err)
	}
}
