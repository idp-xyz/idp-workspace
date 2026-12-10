package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/workspace"
)

const hostileName = "<img src=x onerror=alert(1)>.txt"

// upload stores a text file for who and returns its id and the name the workspace kept.
func (h *h6) upload(who, name string) (string, string) {
	h.t.Helper()
	st, out, _ := raw(h.t, "POST", h.env.api.URL+"/v1/workspaces/us-ops/files?name="+url.QueryEscape(name), h.env.tokens[who], []byte("content of "+name))
	var f map[string]any
	_ = json.Unmarshal(out, &f)
	if st != 201 {
		h.t.Fatalf("upload %q: %d %s", name, st, out)
	}
	return f["id"].(string), f["name"].(string)
}

// askWith starts (or continues) an office conversation with the files attached, in the order given.
func (h *h6) askWith(who, thread, message string, ids ...string) (string, string) {
	h.t.Helper()
	body := map[string]any{"app": "office", "action": "office.run", "input": map[string]any{"message": message, "files": ids}}
	if thread != "" {
		body["threadId"] = thread
	}
	out := h.env.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", who, body)
	res := out["result"].(map[string]any)
	th, run := res["threadId"].(string), res["id"].(string)
	h.runs[th] = run
	return th, run
}

func (h *h6) installOffice() {
	h.t.Helper()
	h.env.must(201, "POST", "/api/v1/apps", "alice", json.RawMessage(officeManifest))
	h.env.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/office", "alice", map[string]any{"version": "1.0.0", "config": map[string]any{}})
}

// hostSays makes idp-host's stream of every run that has attachments hold withheld for the second file and unopenable for the given refs
// (idp-host numbers attachment:N over the files it kept: D43).
func (h *h6) hostSays(refs ...string) {
	h.host.mu.Lock()
	defer h.host.mu.Unlock()
	h.host.extra = func(run string, files []string) string {
		if len(files) == 0 {
			return ""
		}
		var b strings.Builder
		if len(files) >= 3 {
			fmt.Fprintf(&b, "data: {\"type\":\"CUSTOM\",\"name\":\"idp.host/attachment.withheld\",\"value\":{\"ref\":%q,\"name\":\"never stored from here\",\"sensitivity\":\"restricted\"}}\n\n", files[1])
		}
		quoted, _ := json.Marshal(refs)
		fmt.Fprintf(&b, "data: {\"type\":\"CUSTOM\",\"name\":\"idp.host/attachments.unopenable\",\"value\":{\"refs\":%s,\"count\":%d,\"names\":[\"evil\"]}}\n\n", quoted, len(refs))
		return b.String()
	}
}

func (h *h6) runsOf(who, thread string) []map[string]any {
	h.t.Helper()
	out := h.env.must(200, "GET", "/v1/workspaces/us-ops/threads/"+thread+"/runs", who, nil)
	var runs []map[string]any
	for _, r := range out["runs"].([]any) {
		runs = append(runs, r.(map[string]any))
	}
	return runs
}

// The workspace writes what it sent with a run when it records the run; the follower marks what idp-host says of those files; the API
// gives them back to the run's owner and to nobody else; a deleted conversation takes them with it.
func TestRunFilesAreRecordedMarkedServedToTheOwnerAndDeletedWithTheConversation(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.installOffice()
	f1, n1 := h.upload("bob", "合同.txt")
	f2, n2 := h.upload("bob", hostileName)
	f3, n3 := h.upload("bob", "照片.txt")
	// idp-host withholds the second file, so its attachment:1 is the first file and its attachment:2 is the third; the page must show the
	// first and the third (positions 1 and 3 as they were sent), never the second
	h.hostSays("attachment:2", "attachment:1", "<b>x</b>", "attachment:99")
	thread, run := h.askWith("bob", "", "look at these", f1, f2, f3)
	eventually(t, "the run's file rows", func() bool { return h.count(`SELECT count(*) FROM run_files WHERE run = $1`, run) == 3 })
	// the rows are what was sent, in the order sent, with the names the workspace keeps; no content
	rows := h.sql(`SELECT position || '|' || file_id || '|' || name || '|' || media_type FROM run_files WHERE run = $1 ORDER BY position`, run)
	want := []string{"1|" + f1 + "|" + n1, "2|" + f2 + "|" + n2, "3|" + f3 + "|" + n3}
	for i, w := range want {
		if !strings.HasPrefix(rows[i], w+"|text/plain") {
			t.Fatalf("row %d: %q, want %q", i+1, rows[i], w)
		}
	}
	eventually(t, "the follower's marks", func() bool {
		return h.count(`SELECT count(*) FROM run_files WHERE run = $1 AND (withheld OR unopenable)`, run) == 3
	})
	if got := h.sql(`SELECT position::text FROM run_files WHERE run = $1 AND withheld ORDER BY 1`, run); fmt.Sprint(got) != "[2]" {
		t.Errorf("withheld positions: %v", got)
	}
	if got := h.sql(`SELECT position::text FROM run_files WHERE run = $1 AND unopenable ORDER BY 1`, run); fmt.Sprint(got) != "[1 3]" {
		t.Errorf("unopenable positions: %v (the host's 1 and 2, over the kept files, are the sent 1 and 3)", got)
	}
	// a second run of the conversation has no files: nothing is added to it
	_, run2 := h.ask("bob", thread, "no files this time")
	_ = run2

	runs := h.runsOf("bob", thread)
	if len(runs) != 2 {
		t.Fatalf("%v", runs)
	}
	for _, r := range runs {
		switch r["runId"] {
		case run:
			atts := r["attachments"].([]any)
			if len(atts) != 3 {
				t.Fatalf("%v", r)
			}
			for i, a := range atts {
				m := a.(map[string]any)
				wantName := []string{n1, n2, n3}[i]
				_, held := m["withheld"]
				if int(m["position"].(float64)) != i+1 || m["name"] != wantName || m["mediaType"] != "text/plain" || held != (i == 1) || len(m) != 3+map[bool]int{true: 1}[held] || (held && m["withheld"] != true) {
					t.Errorf("attachment %d: %v", i+1, m)
				}
			}
			if fmt.Sprint(r["unopenable"]) != "[1 3]" {
				t.Errorf("unopenable: %v", r["unopenable"])
			}
			if r["status"] != "COMPLETED" { // what idp-host said is kept
				t.Errorf("%v", r)
			}
		default:
			if _, ok := r["attachments"]; ok {
				t.Errorf("a run without files has attachments: %v", r)
			}
			if _, ok := r["unopenable"]; ok {
				t.Errorf("a run without files has unopenable: %v", r)
			}
		}
	}
	// owner-scoped like the run itself: another member, an administrator, another tenant: 404
	for _, who := range []string{"carol", "alice", "erin"} {
		if st, out := h.call("GET", "/v1/workspaces/us-ops/threads/"+thread+"/runs", who, nil); st != 404 {
			t.Errorf("%s read bob's runs: %d %v", who, st, out)
		}
	}
	// the lookup is by subject and workspace too, not only by the ownership check in front of it
	ctx := context.Background()
	if got, err := h.store.RunFilesOf(ctx, h.tenantA, h.workspaceID(), "carol", []string{run}); err != nil || len(got) != 0 {
		t.Errorf("carol's lookup of bob's run: %v %v", got, err)
	}
	if got, err := h.store.RunFilesOf(ctx, h.tenantA, "00000000-0000-4000-8000-000000000000", "bob", []string{run}); err != nil || len(got) != 0 {
		t.Errorf("another workspace's lookup: %v %v", got, err)
	}
	if got, err := h.store.RunFilesOf(ctx, h.tenantA, h.workspaceID(), "bob", []string{run}); err != nil || len(got[run]) != 3 {
		t.Errorf("bob's lookup: %v %v", got, err)
	}

	// another conversation of bob's, with files: it stays when the first is deleted
	t2, run3 := h.askWith("bob", "", "other", f1)
	eventually(t, "the other rows", func() bool { return h.count(`SELECT count(*) FROM run_files WHERE run = $1`, run3) == 1 })
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	h.waitDeleted("bob", thread)
	if n := h.count(`SELECT count(*) FROM run_files WHERE run = ANY($1)`, []string{run, run2}); n != 0 {
		t.Errorf("the deleted conversation's file rows left: %d", n)
	}
	if n := h.count(`SELECT count(*) FROM run_files WHERE run = $1`, run3); n != 1 {
		t.Errorf("the other conversation's rows: %d", n)
	}
	if got := h.runsOf("bob", t2); len(got) != 1 || len(got[0]["attachments"].([]any)) != 1 {
		t.Errorf("%v", got)
	}
}

// A run whose request is replayed (the same Idempotency-Key) writes its rows once; a failed dispatch writes none.
func TestRunFilesAreWrittenOnceAndOnlyForARunThatStarted(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.installOffice()
	f1, _ := h.upload("bob", "a.txt")
	body := map[string]any{"app": "office", "action": "office.run", "input": map[string]any{"message": "x", "files": []string{f1}}}
	first := h.env.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", body, "Idempotency-Key", "key-run-files-1")
	h.env.must(200, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", body, "Idempotency-Key", "key-run-files-1")
	run := first["result"].(map[string]any)["id"].(string)
	eventually(t, "the row", func() bool { return h.count(`SELECT count(*) FROM run_files WHERE run = $1`, run) == 1 })
	if n := h.count(`SELECT count(*) FROM run_files`); n != 1 {
		t.Errorf("rows after a replay: %d", n)
	}
	// someone else's file is refused before anything starts, and leaves no row
	h.env.must(422, "POST", "/v1/workspaces/us-ops/actions/invoke", "carol", body)
	if n := h.count(`SELECT count(*) FROM run_files`); n != 1 {
		t.Errorf("rows after a refusal: %d", n)
	}
}

func (h *h6) marks(run string) string {
	h.t.Helper()
	return h.sql(`SELECT coalesce(string_agg(position || ':' || withheld || ':' || unopenable, ' ' ORDER BY position), '') FROM run_files WHERE run = $1`, run)[0]
}

// The store keeps the marks in every combination, including the common ones where one of the two lists is empty (a NULL array would make the update fail).
func TestMarkRunFilesStoresEveryCombinationAndAPositionPastTheEnd(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.installOffice()
	ctx := context.Background()
	f1, _ := h.upload("bob", "a.txt")
	f2, _ := h.upload("bob", "b.txt")
	f3, _ := h.upload("bob", "c.txt")
	ask := func(ids ...string) string {
		th, run := h.askWith("bob", "", "x", ids...)
		_ = th
		eventually(t, "the rows", func() bool { return h.count(`SELECT count(*) FROM run_files WHERE run = $1`, run) == len(ids) })
		return run
	}
	unopenableOnly, withheldOnly, neither, both, beyond := ask(f1), ask(f1), ask(f1, f2), ask(f1, f2, f3), ask(f1, f2, f3)
	mark := func(run string, withheld []string, unopenable []int) {
		found, err := h.store.MarkRunFiles(ctx, h.tenantA, run, withheld, unopenable)
		if err != nil || !found {
			t.Fatalf("%s: found %v, %v", run, found, err)
		}
	}
	mark(unopenableOnly, nil, []int{1})
	mark(withheldOnly, []string{f1}, nil)
	mark(neither, nil, nil)
	mark(both, []string{f2}, []int{2}) // idp-host's attachment:2 is the third file as sent
	mark(beyond, []string{f2}, []int{1, 2, 3})
	for run, want := range map[string]string{
		unopenableOnly: "1:false:true", withheldOnly: "1:true:false", neither: "1:false:false 2:false:false",
		both: "1:false:false 2:true:false 3:false:true", beyond: "1:false:true 2:true:false 3:false:true",
	} {
		if got := h.marks(run); got != want {
			t.Errorf("marks of %s: %q, want %q", run, got, want)
		}
	}
	// the host's attachment:3 is none of the two files it kept: it is stored as a position past the end of the three files sent
	got, err := h.store.RunFilesOf(ctx, h.tenantA, h.workspaceID(), "bob", []string{beyond})
	if err != nil || len(got[beyond]) != 3 || fmt.Sprint(got[beyond][0].Extra) != "[4]" || len(got[beyond][1].Extra) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	// the page that is opened again sees the same position the live page names
	th := h.sql(`SELECT result->>'threadId' FROM action_invocations WHERE result->>'id' = $1`, beyond)[0]
	runs := h.runsOf("bob", th)
	if fmt.Sprint(runs[0]["unopenable"]) != "[1 3 4]" {
		t.Errorf("unopenable: %v", runs[0]["unopenable"])
	}
	// a run without rows is not found, and it is no error
	if found, err := h.store.MarkRunFiles(ctx, h.tenantA, "ws_nothing", []string{f1}, []int{1}); err != nil || found {
		t.Errorf("a run without rows: %v %v", found, err)
	}
}

// The follower, end to end, for a run of one file that idp-host could not open.
func TestTheFollowerMarksAnUnopenableOnlyRun(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.installOffice()
	f1, _ := h.upload("bob", "a.txt")
	h.hostSays("attachment:1")
	_, run := h.askWith("bob", "", "x", f1)
	eventually(t, "the mark", func() bool { return h.marks(run) == "1:false:true" })
}

// Nothing is written for a run of a conversation that is being deleted (or was), and nothing for a run that did not start.
func TestRunFilesAreNotWrittenForADeletedConversationOrAFailedDispatch(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.installOffice()
	ctx := context.Background()
	f1, _ := h.upload("bob", "a.txt")
	record := func(run, thread string) {
		v := workspace.Invocation{ID: postgres.NewUUID(), WorkspaceID: h.workspaceID(), Subject: "bob", App: "office", AppVersion: "1.0.0", Action: "office.run", InputDigest: "sha256:x",
			Target: workspace.Target{Kind: workspace.TargetHostRun, Agent: "office-assistant"}, Status: workspace.InvocationSucceeded,
			Result: json.RawMessage(fmt.Sprintf(`{"system":"host","kind":"run","id":%q,"threadId":%q}`, run, thread)),
			Files:  []workspace.RunFile{{Position: 1, FileID: f1, Name: "a.txt", MediaType: "text/plain"}}}
		if _, _, err := h.store.RecordInvocation(ctx, h.tenantA, v, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	h.exec(`INSERT INTO thread_deletions (id, tenant_id, workspace_id, subject, thread_id) VALUES (gen_random_uuid(), $1::uuid, $2::uuid, 'bob', 'thr_going')`, h.tenantA, h.workspaceID())
	h.exec(`INSERT INTO run_tombstones (tenant_id, run, kind, ref) VALUES ($1::uuid, 'ws_tomb', 'deletion', gen_random_uuid())`, h.tenantA)
	record("ws_in_going", "thr_going")
	record("ws_tomb", "thr_other")
	record("ws_fine", "thr_other")
	for run, want := range map[string]int{"ws_in_going": 0, "ws_tomb": 0, "ws_fine": 1} {
		if n := h.count(`SELECT count(*) FROM run_files WHERE run = $1`, run); n != want {
			t.Errorf("%s: %d rows, want %d", run, n, want)
		}
	}
	// idp-host refuses the run: the invocation is recorded as failed, with no files
	before := h.count(`SELECT count(*) FROM run_files`)
	for _, status := range []int{503, 409} {
		h.host.mu.Lock()
		h.host.postStatus = status
		h.host.mu.Unlock()
		st, out := h.call("POST", "/v1/workspaces/us-ops/actions/invoke", "bob", map[string]any{"app": "office", "action": "office.run", "input": map[string]any{"message": "x", "files": []string{f1}}})
		if st == 201 {
			t.Fatalf("the dispatch did not fail: %d %v", st, out)
		}
		if n := h.count(`SELECT count(*) FROM run_files`); n != before {
			t.Errorf("host %d: rows %d -> %d", status, before, n)
		}
	}
	if n := h.count(`SELECT count(*) FROM action_invocations WHERE status = 'failed' AND subject = 'bob'`); n < 2 {
		t.Errorf("the failed invocations are recorded: %d", n)
	}
}
