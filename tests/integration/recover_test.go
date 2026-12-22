package integration

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/api"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/runs"
	"idp-workspace/internal/runs/runstest"
	"idp-workspace/internal/workspace"
)

// The recovery of run items whose follower was lost (ADR-0001 D71-D75), on a real PostgreSQL and a fake idp-host that closes its streams as the real
// one does.

const lostSummary = "The workspace could not follow run %s."

type recovery struct {
	*env
	h        *runstest.Host
	ws, eu   string // the ids of us-ops and eu-ops
	follower *runs.Follower
}

func newRecovery(t *testing.T) *recovery {
	e := newEnv(t)
	x := &recovery{env: e, h: runstest.New(t)}
	x.ws = e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US"})["workspaceId"].(string)
	x.eu = e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "eu-ops", "displayName": "EU"})["workspaceId"].(string)
	for _, w := range []string{"us-ops", "eu-ops"} {
		for _, m := range []string{"bob", "carol"} {
			e.must(200, "PUT", "/api/v1/workspaces/"+w+"/members/"+m, "alice", map[string]any{"roles": []string{}})
		}
	}
	x.follower = &runs.Follower{Store: e.store, Files: e.store, Tickets: e.store, TicketTTL: time.Hour, Stuck: e.store, Endpoint: x.h.URL, MaxWait: time.Second,
		Recovery: runs.Recovery{Every: time.Millisecond, StatusWait: 2 * time.Second, ReplayWait: 2 * time.Second}}
	e.app.Runs = x.follower
	e.app.Dispatcher.Host.Endpoint = x.h.URL
	return x
}

func (x *recovery) run(subject, wsID, id string) runs.Run {
	return runs.Run{Tenant: x.tenantA, Workspace: wsID, Subject: subject, Token: "tok", RunID: id, Thread: "thr_" + id, Title: "Ask"}
}

// invoked records that subject started the run from the workspace.
func (x *recovery) invoked(subject, wsID, id string) {
	x.t.Helper()
	if _, _, err := x.store.RecordInvocation(x.t.Context(), x.tenantA, workspace.Invocation{ID: postgres.NewUUID(), WorkspaceID: wsID, Subject: subject, App: "orders", AppVersion: "1.0.0", Action: "order.review",
		InputDigest: "sha256:x", Target: workspace.Target{Kind: workspace.TargetHostRun, Agent: "a"}, Status: workspace.InvocationSucceeded,
		Result: json.RawMessage(fmt.Sprintf(`{"system":"host","id":%q,"threadId":%q}`, id, "thr_"+id))}, "", ""); err != nil {
		x.t.Fatal(err)
	}
}

// lost is a run the member started, with an item that still says it is running.
func (x *recovery) lost(subject, wsID, id string) {
	x.t.Helper()
	x.invoked(subject, wsID, id)
	if err := x.follower.Started(x.t.Context(), x.run(subject, wsID, id)); err != nil {
		x.t.Fatal(err)
	}
}

type row struct {
	title, summary string
	version        int
	updated        time.Time
	sources        bool
}

func (x *recovery) item(id string) (r row) {
	x.t.Helper()
	conn, err := pgx.Connect(x.t.Context(), x.ownerURL)
	if err != nil {
		x.t.Fatal(err)
	}
	defer conn.Close(x.t.Context())
	if err := conn.QueryRow(x.t.Context(), `SELECT title, summary, version, updated_at, sources IS NOT NULL FROM inbox_items WHERE external_ref = $1`, "run:"+id).Scan(&r.title, &r.summary, &r.version, &r.updated, &r.sources); err != nil {
		x.t.Fatal(err)
	}
	return r
}

func (x *recovery) exec(q string, args ...any) {
	x.t.Helper()
	conn, err := pgx.Connect(x.t.Context(), x.ownerURL)
	if err != nil {
		x.t.Fatal(err)
	}
	defer conn.Close(x.t.Context())
	if _, err := conn.Exec(x.t.Context(), q, args...); err != nil {
		x.t.Fatal(err)
	}
}

func (x *recovery) stuck(q postgres.StuckRunQuery) (ids []string) {
	x.t.Helper()
	got, err := x.store.StuckRuns(x.t.Context(), x.tenantA, x.ws, "bob", q)
	if err != nil {
		x.t.Fatal(err)
	}
	for _, r := range got {
		ids = append(ids, r.RunID)
	}
	return ids
}

func answered(text string) runstest.Run {
	return runstest.Run{Status: "COMPLETED", FinishedAt: time.Now().Add(-time.Hour), Events: []string{`{"type":"RUN_STARTED"}`, `{"type":"TEXT_MESSAGE_START"}`, fmt.Sprintf(`{"type":"TEXT_MESSAGE_CONTENT","delta":%q}`, text), `{"type":"TEXT_MESSAGE_END"}`,
		`{"type":"CUSTOM","name":"idp.host/run.sources","value":{"sources":[{"n":1,"title":"T","url":"https://a.example/","cited":true}]}}`, `{"type":"RUN_FINISHED"}`}}
}

const asks = `{"type":"RUN_FINISHED","outcome":{"type":"interrupt","interrupts":[{"type":"confirmation","tool":"a__b","expiresAt":"2999-01-01T09:30:00.123456789Z"}]}}`

// R4: whatever a follower writes after a run's end, the row stays as it is: no new version, no event of the stream; and an end replaces "could not follow".
func TestARunsItemInTheTableOnlyMovesForward(t *testing.T) {
	x := newRecovery(t)
	x.h.Set("run_1", answered("The answer."))
	x.lost("bob", x.ws, "run_1")
	x.follower.Follow(x.run("bob", x.ws, "run_1"))
	was := x.item("run_1")
	if was.title != "Ask — finished" || was.summary != "The answer." || !was.sources || was.version != 2 {
		t.Fatalf("%+v", was)
	}
	stale := runstest.New(t)
	stale.Set("run_1", runstest.Run{Status: "AWAITING_INPUT", Events: []string{`{"type":"RUN_STARTED"}`, asks, `{"type":"RUN_STARTED"}`}, CutAfter: 3})
	late := &runs.Follower{Store: x.store, Endpoint: stale.URL, MaxWait: time.Second}
	if err := late.Started(t.Context(), x.run("bob", x.ws, "run_1")); err != nil { // running
		t.Fatal(err)
	}
	late.Follow(x.run("bob", x.ws, "run_1")) // awaiting, running again, result unavailable
	if now := x.item("run_1"); now != was {
		t.Errorf("a late follower changed the end of the run: %+v, it was %+v", now, was)
	}
	// the other way round
	x.h.Set("run_2", answered("The answer."))
	x.lost("bob", x.ws, "run_2")
	late.Follow(x.run("bob", x.ws, "run_2"))
	if now := x.item("run_2"); now.title != "Ask — result unavailable" {
		t.Fatalf("%+v", now)
	}
	x.follower.Follow(x.run("bob", x.ws, "run_2"))
	if now := x.item("run_2"); now.title != "Ask — finished" || !now.sources {
		t.Errorf("an end does not replace a lost follow: %+v", now)
	}
}

// R4: the two at the same time: the end wins, whoever comes last.
func TestTwoFollowersRaceAndTheEndStays(t *testing.T) {
	x := newRecovery(t)
	cut := runstest.New(t) // its stream breaks off: "result unavailable", at about the same moment as the end
	dead := &runs.Follower{Store: x.store, Endpoint: cut.URL, MaxWait: time.Second}
	for i := range 25 {
		id := fmt.Sprintf("run_%d", i)
		cut.Set(id, runstest.Run{Status: "RUNNING", Events: []string{`{"type":"RUN_STARTED"}`}, CutAfter: 1})
		x.h.Set(id, answered("The answer."))
		x.lost("bob", x.ws, id)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); x.follower.Follow(x.run("bob", x.ws, id)) }()
		go func() { // a little later each time, so that both orders of the last writes come up
			defer wg.Done()
			time.Sleep(time.Duration(i) * 400 * time.Microsecond)
			dead.Follow(x.run("bob", x.ws, id))
		}()
		wg.Wait()
		if now := x.item(id); now.title != "Ask — finished" || !now.sources {
			t.Fatalf("%s: %+v", id, now)
		}
	}
}

// R13: the version the recovery read is compared under the row's lock: of two writers that read the same version, one writes. The reference is not a
// run's, so that nothing but the row's lock keeps them apart.
func TestTheVersionIsComparedUnderTheRowsLock(t *testing.T) {
	x := newRecovery(t)
	in := postgres.ItemInput{ExternalRef: "cas", Kind: "run", Title: "0", Ref: workspace.Ref{System: "host", Kind: "run", ID: "x"}, Assignees: workspace.Assignees{Subjects: []string{"bob"}}}
	it, _, err := x.store.PutItem(t.Context(), x.tenantA, x.ws, "p", in)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		version := it.Version
		var wg sync.WaitGroup
		for _, who := range []string{"a", "b", "c"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				mine := in
				mine.Title = fmt.Sprint(who, i)
				mine.Allow = func(stored *workspace.InboxItem) bool { return stored.Version == version }
				if _, _, err := x.store.PutItem(t.Context(), x.tenantA, x.ws, "p", mine); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if it, err = x.store.GetItem(t.Context(), x.tenantA, x.ws, it.ID, "bob", nil); err != nil || it.Version != version+1 {
			t.Fatalf("round %d: version %d after %d: %v", i, it.Version, version, err)
		}
	}
}

// R13: between the recovery's reading and its writing a live follower says that the run goes on.
func TestTheRecoveryLosesToALiveFollower(t *testing.T) {
	x := newRecovery(t)
	past := time.Now().Add(-time.Minute)
	x.lost("bob", x.ws, "run_1")
	x.exec(`UPDATE inbox_items SET title = 'Ask — awaiting confirmation', summary = 'x', due_at = $1, version = 3`, past)
	x.h.Set("run_1", runstest.Run{Status: "AWAITING_INPUT", Events: []string{`{"type":"RUN_STARTED"}`, asks}})
	got, err := x.store.StuckRuns(t.Context(), x.tenantA, x.ws, "bob", all())
	if err != nil || len(got) != 1 || got[0].Version != 3 || got[0].Thread != "thr_run_1" || got[0].Title != "Ask — awaiting confirmation" || got[0].DueAt == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if err := x.follower.Started(t.Context(), x.run("bob", x.ws, "run_1")); err != nil { // the live follower: running, version 4
		t.Fatal(err)
	}
	was := x.item("run_1")
	if _, err := x.follower.Recover(x.run("bob", x.ws, "run_1"), got[0], true); err != nil {
		t.Fatal(err)
	}
	if now := x.item("run_1"); now != was || now.title != "Ask — running" || now.version != 4 {
		t.Errorf("the recovery undid it: %+v, it was %+v", now, was)
	}
	// with nothing in between it writes, once: the second time the item says it already (its time is kept to the microsecond)
	for range 2 {
		got, _ = x.store.StuckRuns(t.Context(), x.tenantA, x.ws, "bob", all())
		got[0].Title = "Ask — running"
		if _, err := x.follower.Recover(x.run("bob", x.ws, "run_1"), got[0], true); err != nil {
			t.Fatal(err)
		}
	}
	if now := x.item("run_1"); now.title != "Ask — awaiting confirmation" || now.version != 5 {
		t.Errorf("%+v", now)
	}
}

func all() postgres.StuckRunQuery {
	return postgres.StuckRunQuery{Producer: runs.Producer, Suffixes: []string{" — running", " — awaiting confirmation", " — waiting for input", " — result unavailable"}, Settled: "The run is no longer on idp-host.",
		Since: time.Now().Add(-30 * 24 * time.Hour), Limit: 20}
}

// The candidates (D72): each row that is left out differs from the first in one thing.
func TestWhichItemsTheRecoveryLooksAt(t *testing.T) {
	x := newRecovery(t)
	set := func(id, what string) func() {
		return func() {
			x.lost("bob", x.ws, id)
			x.exec(`UPDATE inbox_items SET `+what+` WHERE external_ref = $1`, "run:"+id)
		}
	}
	want := []string{}
	for _, c := range []struct {
		id   string
		in   bool
		make func()
	}{
		{"running", true, func() { x.lost("bob", x.ws, "running") }},
		{"awaiting", true, set("awaiting", `title = 'Ask — awaiting confirmation'`)},
		{"input", true, set("input", `title = 'Ask — waiting for input'`)},
		{"unavailable", true, set("unavailable", `title = 'Ask — result unavailable', summary = 'The workspace could not follow run unavailable.'`)},
		{"twenty-nine_days", true, set("twenty-nine_days", `updated_at = now() - interval '29 days'`)},
		{"started_twice", true, func() { x.lost("bob", x.ws, "started_twice"); x.invoked("bob", x.ws, "started_twice") }},

		{"of_carol", false, func() {
			x.invoked("carol", x.ws, "of_carol")
			_ = x.follower.Started(t.Context(), x.run("bob", x.ws, "of_carol"))
		}},
		{"from_eu", false, func() {
			x.invoked("bob", x.eu, "from_eu")
			_ = x.follower.Started(t.Context(), x.run("bob", x.ws, "from_eu"))
		}},
		{"never_invoked", false, func() { _ = x.follower.Started(t.Context(), x.run("bob", x.ws, "never_invoked")) }},
		{"failed_invocation", false, func() {
			x.lost("bob", x.ws, "failed_invocation")
			x.exec(`UPDATE action_invocations SET status = 'failed' WHERE result->>'id' = 'failed_invocation'`)
		}},
		{"a_webhook", false, func() {
			x.lost("bob", x.ws, "a_webhook")
			x.exec(`UPDATE action_invocations SET target = '{"kind":"webhook"}' WHERE result->>'id' = 'a_webhook'`)
		}},
		{"in_eu", false, func() { x.lost("bob", x.eu, "in_eu") }},
		{"other_producer", false, set("other_producer", `producer = 'svc-eer'`)},
		{"to_carol", false, set("to_carol", `assignee_subjects = '{carol}'`)},
		{"to_both", false, set("to_both", `assignee_subjects = '{bob,carol}'`)},
		{"to_a_role", false, set("to_a_role", `assignee_roles = '{approver}'`)},
		{"to_everybody", false, set("to_everybody", `assignee_subjects = '{}'`)},
		{"resolved", false, set("resolved", `status = 'resolved'`)},
		{"withdrawn", false, set("withdrawn", `status = 'withdrawn'`)},
		{"a_task", false, set("a_task", `kind = 'task'`)},
		{"thirty-one_days", false, set("thirty-one_days", `updated_at = now() - interval '31 days'`)},
		{"gone", false, set("gone", `title = 'Ask — result unavailable', summary = 'The run is no longer on idp-host.'`)},
		{"finished", false, set("finished", `title = 'Ask — finished'`)},
		{"failed", false, set("failed", `title = 'Ask — failed'`)},
		{"erased", false, set("erased", `title = '[erased]'`)},
		{"another_end", false, set("another_end", `title = 'Ask — paused'`)},
		{"skipped", false, func() { x.lost("bob", x.ws, "skipped") }},
	} {
		c.make()
		if c.in {
			want = append(want, c.id)
		}
	}
	q := all()
	q.Skip = []string{"skipped"}
	got := x.stuck(q)
	for _, id := range want {
		if !contains(got, id) {
			t.Errorf("%s is not looked at", id)
		}
	}
	for _, id := range got {
		if !contains(want, id) {
			t.Errorf("%s is looked at", id)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d rows, want %d: %v", len(got), len(want), got)
	}
	// the last change first, and no more than asked for
	x.exec(`UPDATE inbox_items SET updated_at = now() + interval '1 minute' WHERE external_ref = 'run:input'`)
	q.Limit = 1
	if got := x.stuck(q); fmt.Sprint(got) != "[input]" {
		t.Errorf("the first: %v", got)
	}
	// another tenant sees nothing of it
	if rows, err := x.store.StuckRuns(t.Context(), x.tenantB, x.ws, "bob", all()); err != nil || len(rows) != 0 {
		t.Errorf("another tenant: %v %v", rows, err)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// A member opens the inbox: what was lost gets its end, with the credential of that request.
func TestReadingTheInboxRepairsWhatWasLost(t *testing.T) {
	x := newRecovery(t)
	x.lost("bob", x.ws, "run_1")
	x.lost("bob", x.ws, "run_2")
	x.lost("bob", x.ws, "run_3")
	x.exec(`UPDATE inbox_items SET title = 'Ask — result unavailable', summary = $1 WHERE external_ref = 'run:run_2'`, fmt.Sprintf(lostSummary, "run_2"))
	x.h.Set("run_1", answered("The answer."))
	x.h.Set("run_2", runstest.Run{Status: "AWAITING_INPUT", Events: []string{`{"type":"RUN_STARTED"}`, asks}})
	x.must(200, "GET", "/v1/workspaces/us-ops/inbox", "bob", nil)
	eventually(t, "the items", func() bool {
		return x.item("run_1").title == "Ask — finished" && x.item("run_2").title == "Ask — awaiting confirmation" && x.item("run_3").summary == "The run is no longer on idp-host."
	})
	if it := x.item("run_1"); it.summary != "The answer." || !it.sources {
		t.Errorf("%+v", it)
	}
	if got := x.h.Tokens(); len(got) != 1 || got[0] != x.tokens["bob"] {
		t.Errorf("idp-host was asked with %d tokens, not with bob's alone", len(got))
	}
}

// R6: nobody's runs but the member's own are asked about, whatever an item says and whoever reads.
func TestOnlyTheMembersOwnRunsAreAskedAbout(t *testing.T) {
	x := newRecovery(t)
	x.invoked("carol", x.ws, "of_carol")
	_ = x.follower.Started(t.Context(), x.run("bob", x.ws, "of_carol")) // an item for bob that points at carol's run
	x.h.Set("of_carol", answered("carol's secret"))
	x.lost("bob", x.ws, "of_bob")
	x.h.Set("of_bob", answered("bob's"))
	x.lost("alice", x.ws, "of_alice")
	x.h.Set("of_alice", answered("alice's"))
	x.must(200, "GET", "/v1/workspaces/us-ops/inbox", "alice", nil) // an administrator
	eventually(t, "alice's own", func() bool { return x.item("of_alice").title == "Ask — finished" })
	if got := x.h.Requests("of_bob"); len(got) != 0 {
		t.Errorf("an administrator's reading asked about bob's run: %v", got)
	}
	x.must(200, "GET", "/v1/workspaces/us-ops/inbox", "bob", nil)
	eventually(t, "bob's own", func() bool { return x.item("of_bob").title == "Ask — finished" })
	if got := x.h.Requests("of_carol"); len(got) != 0 || strings.Contains(x.item("of_carol").summary, "secret") {
		t.Errorf("carol's run was asked about for bob: %v", got)
	}
}

// R1, R2: a host that does not answer does not hold the inbox up, and twenty readings are one round.
func TestReadingTheInboxDoesNotWaitAndDoesNotMultiply(t *testing.T) {
	x := newRecovery(t)
	x.follower.Recovery.Every = time.Hour
	x.h.Before = func(_ http.ResponseWriter, r *http.Request) bool { <-r.Context().Done(); return true }
	x.lost("bob", x.ws, "run_1")
	x.lost("bob", x.eu, "run_eu")
	start := time.Now()
	for range 20 {
		x.must(200, "GET", "/v1/workspaces/us-ops/inbox", "bob", nil)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Errorf("twenty readings took %v", d)
	}
	x.must(200, "GET", "/v1/workspaces/eu-ops/inbox", "bob", nil)
	eventually(t, "the other workspace's round", func() bool { return len(x.h.Requests("run_eu")) == 1 })
	if n := len(x.h.Requests("run_1")); n != 1 {
		t.Errorf("%d requests for one round", n)
	}
}

// The open stream asks too: when it is opened, and while it is open; an item then arrives on it.
func TestTheOpenStreamRepairsWhatWasLost(t *testing.T) {
	x := newRecovery(t)
	old := api.StreamPoll
	api.StreamPoll = 30 * time.Millisecond
	t.Cleanup(func() { x.api.Close(); api.StreamPoll = old })
	x.app.RecoverAsk = 50 * time.Millisecond
	x.lost("bob", x.ws, "run_1")
	x.h.Set("run_1", answered("first"))
	req, _ := http.NewRequestWithContext(t.Context(), "GET", x.api.URL+"/v1/workspaces/us-ops/inbox/stream", nil)
	req.Header.Set("Authorization", "Bearer "+x.tokens["bob"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 100)
	go func() {
		for sc := bufio.NewScanner(resp.Body); sc.Scan(); {
			lines <- sc.Text()
		}
	}()
	arrives := func(what string) {
		t.Helper()
		for limit := time.After(10 * time.Second); ; {
			select {
			case l := <-lines:
				if strings.Contains(l, what) {
					return
				}
			case <-limit:
				t.Fatalf("%q did not arrive", what)
			}
		}
	}
	arrives(`"summary":"first"`)
	x.h.Set("run_2", answered("second")) // lost while the stream is open
	x.lost("bob", x.ws, "run_2")
	arrives(`"summary":"second"`)
}

// R14: a token that is accepted within the leeway only is not used for a round, which it would waste.
func TestAnExpiredTokenStartsNoRound(t *testing.T) {
	x := newRecovery(t)
	x.lost("bob", x.ws, "run_1")
	x.h.Set("run_1", answered("ok"))
	fresh := x.tokens["bob"]
	x.token("bob", -5*time.Second, authorization.RoleMember)
	x.must(200, "GET", "/v1/workspaces/us-ops/inbox", "bob", nil)
	time.Sleep(200 * time.Millisecond)
	if n := x.h.Requests(""); len(n) != 0 {
		t.Errorf("asked with an expired token: %v", n)
	}
	x.tokens["bob"] = fresh
	x.must(200, "GET", "/v1/workspaces/us-ops/inbox", "bob", nil)
	eventually(t, "the repair", func() bool { return x.item("run_1").title == "Ask — finished" })
}

// R12: an erased item stays as it is, whatever the recovery had read before.
func TestAnErasedItemIsNotWritten(t *testing.T) {
	x := newRecovery(t)
	x.lost("bob", x.ws, "run_1")
	x.h.Set("run_1", answered("secret"))
	got, _ := x.store.StuckRuns(t.Context(), x.tenantA, x.ws, "bob", all())
	x.exec(`UPDATE inbox_items SET title = '[erased]', summary = '', assignee_subjects = '{}'`)
	was := x.item("run_1")
	if read, err := x.follower.Recover(x.run("bob", x.ws, "run_1"), got[0], true); !read || err != nil {
		t.Fatal(read, err)
	}
	if now := x.item("run_1"); now != was {
		t.Errorf("%+v", now)
	}
}

// R12: a conversation that was deleted between the recovery's reading and its writing gets no item back.
func TestTheRecoveryDoesNotBringADeletedConversationBack(t *testing.T) {
	h := newH6(t)
	h.setup()
	h.host.hold = make(chan struct{}) // the live follower stays silent
	t.Cleanup(func() { close(h.host.hold) })
	thread, run := h.ask("bob", "", "q")
	fake := runstest.New(t)
	fake.Set(run, answered("back again"))
	f := &runs.Follower{Store: h.store, Files: h.store, Stuck: h.store, Endpoint: fake.URL}
	got, err := h.store.StuckRuns(t.Context(), h.tenantA, h.workspaceID(), "bob", all())
	if err != nil || len(got) != 1 || got[0].Thread != thread {
		t.Fatalf("%+v %v", got, err)
	}
	h.startWorker()
	h.must(202, "DELETE", "/v1/workspaces/us-ops/conversations/"+thread, "bob", nil)
	h.waitDeleted("bob", thread)
	if read, err := f.Recover(runs.Run{Tenant: h.tenantA, Workspace: h.workspaceID(), Subject: "bob", Token: "tok", RunID: run, Thread: thread, Title: "Ask"}, got[0], true); !read || err != nil {
		t.Fatal(read, err)
	}
	if n := h.count(`SELECT count(*) FROM inbox_items WHERE external_ref = $1`, "run:"+run); n != 0 {
		t.Error("the item is back")
	}
	if got, _ := h.store.StuckRuns(t.Context(), h.tenantA, h.workspaceID(), "bob", all()); len(got) != 0 {
		t.Errorf("still looked at: %+v", got)
	}
}
