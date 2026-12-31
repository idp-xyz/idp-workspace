package integration

// D131: what is due is registered, started once, followed and ended. The identity provider and idp-host are doubles, the store is real, the clock is the
// test's.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/identity"
	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/api"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/runs"
	"idp-workspace/internal/schedule"
	"idp-workspace/internal/schedule/scheduletest"
	"idp-workspace/internal/workspace"
)

// scheduledManifest is the orders app whose first action may run on its own.
func scheduledManifest(version string) string {
	m := strings.Replace(ordersManifest, "WEBHOOK", "http://127.0.0.1:9/hook", 1)
	m = strings.Replace(m, `"version": "1.2.0"`, `"version": "`+version+`"`, 1)
	return strings.Replace(m, `"target": {"kind": "host.run"`, `"schedulable": true, "target": {"kind": "host.run"`, 1)
}

type schedules struct {
	*grants
	agents *scheduletest.Host
	ws     string
	w      *schedule.Worker
	ctx    context.Context
	stop   context.CancelFunc
	mu     sync.Mutex
	counts map[string]int
	all    []*schedule.Worker
}

func newSchedules(t *testing.T) *schedules {
	t.Helper()
	g := newGrants(t)
	g.idp.Put(scheduletest.User{Name: "alice", Sub: "sub-of-alice", Tenant: g.tenantA, Roles: []string{authorization.RoleAdmin}})
	g.idp.Put(scheduletest.User{Name: "ann", Sub: "sub-of-ann", Tenant: g.tenantA, Roles: []string{authorization.RoleAdmin}}) // an administrator who is in no workspace
	g.idp.Put(scheduletest.User{Name: "dan", Sub: "sub-of-dan", Tenant: g.tenantA, Roles: []string{authorization.RoleMember}})
	for _, who := range []string{"alice", "ann", "bob", "carol", "dan", "erin"} {
		g.tokens[who] = g.idp.Token(who, "shell-"+who)
	}
	s := &schedules{grants: g, agents: scheduletest.NewHost(t), counts: map[string]int{}}
	s.agents.Set(func(k *scheduletest.HostKnobs) { k.Now = g.clock.Now })
	verifier, err := identity.NewDevVerifier(scheduleProfile, []byte(devSecret))
	if err != nil {
		t.Fatal(err)
	}
	g.app.Auth = verifier
	g.app.Dispatcher = s.dispatcher()
	g.app.Runs = &runs.Follower{Store: g.store, Endpoint: s.agents.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	g.usOps(scheduledManifest("1.2.0"))
	g.must(200, "PUT", "/api/v1/workspaces/us-ops/members/carol", "alice", map[string]any{"roles": []string{}})
	s.ws = g.must(200, "GET", "/v1/workspaces/us-ops", "bob", nil)["workspace"].(map[string]any)["workspaceId"].(string)
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.w = s.worker()
	g.app.Schedules = &api.Schedules{Grants: s.w.Grants, Limits: s.w.Limits, Kick: s.w.Kick}
	g.api = httptest.NewServer(g.app.Handler()) // the routes are there when it is on
	t.Cleanup(g.api.Close)
	t.Cleanup(func() {
		s.stop()
		for _, w := range s.all {
			w.Wait()
		}
	})
	return s
}

func (s *schedules) dispatcher() *dispatch.Dispatcher {
	return &dispatch.Dispatcher{Host: &dispatch.Downstream{Name: "idp-host", Endpoint: s.agents.URL, Auth: dispatch.AuthExchange, Timeout: 10 * time.Second,
		Exchange: &dispatch.Exchanger{TokenURL: s.idp.URL + "/token", ClientID: "idp-workspace", ClientSecret: func() (string, error) { return "s", nil }, Audience: "idp-host"}}}
}

// worker is another replica.
func (s *schedules) worker() *schedule.Worker {
	log := slog.New(slog.NewTextHandler(s.log, nil))
	g := s.g // a replica has its own memory of what it has read
	w := &schedule.Worker{Store: s.store, Grants: &schedule.Grants{Store: g.Store, Client: g.Client, Keys: g.Keys, Verify: g.Verify, Now: g.Now, Log: g.Log}, Dispatch: s.dispatcher(),
		Runs: &runs.Follower{Endpoint: s.agents.URL, Log: log}, Limits: postgres.DefaultScheduleLimits, Log: log, Now: s.clock.Now, After: s.clock.After,
		Count: func(state, code string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.counts[strings.Trim(state+"/"+code, "/")]++
		}}
	s.all = append(s.all, w)
	return w
}

// counted waits for what the workers have counted; it is counted after it was written.
func (s *schedules) counted(want map[string]int) {
	s.t.Helper()
	var got map[string]int
	defer func() {
		if !maps.Equal(got, want) {
			s.t.Errorf("counted: %v, want %v", got, want)
		}
	}()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && !maps.Equal(got, want); time.Sleep(3 * time.Millisecond) {
		s.mu.Lock()
		got = maps.Clone(s.counts)
		s.mu.Unlock()
	}
}

const say = `{"message":"Which orders are late?"}`

func daily(at string) workspace.ScheduleRule {
	return workspace.ScheduleRule{Days: []int{1, 2, 3, 4, 5, 6, 7}, At: []string{at}, TZ: "Asia/Shanghai"}
}

// make makes a schedule every day at a time of Shanghai; the clock of a test starts at 11:00 there, on the last day of 2026.
func (s *schedules) make(who, name, at string) *workspace.Schedule {
	s.t.Helper()
	out, _, err := s.store.CreateSchedule(context.Background(), s.tenantA, postgres.NewSchedule{WorkspaceID: s.ws, Subject: who, App: "orders", Action: "order.review", Request: strings.Repeat("0", 64), Name: name,
		Input: json.RawMessage(say), Rule: daily(at)}, postgres.DefaultScheduleLimits)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *schedules) get(who, id string) *workspace.Schedule {
	s.t.Helper()
	out, err := s.store.GetSchedule(context.Background(), s.tenantA, s.ws, who, id)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

// firings are a schedule's, the latest first, as "status/code".
func (s *schedules) firings(who, id string) string {
	s.t.Helper()
	all, err := s.store.ListFirings(context.Background(), s.tenantA, s.ws, who, id, 100)
	if err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for _, f := range all {
		out = append(out, strings.TrimSuffix(f.Status+"/"+f.Code, "/"))
	}
	return strings.Join(out, " ")
}

func (s *schedules) until(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(8 * time.Second); !ok(); time.Sleep(3 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("%s: never\n%s\n%s", what, s.asOwner(`SELECT due_at, status, code, run_id, attempts, not_before, lease_until FROM schedule_firings ORDER BY due_at`), s.log)
		}
	}
}

// becomes waits until the firings of a schedule are so.
func (s *schedules) becomes(who, id, want string) {
	s.t.Helper()
	s.until(want, func() bool { return s.firings(who, id) == want })
}

// pass moves the clock in steps, with a look for work at each. A start that is under way gets a moment to end: a slow machine must not look like an hour.
func (s *schedules) pass(d, step time.Duration, workers ...*schedule.Worker) {
	s.t.Helper()
	if len(workers) == 0 {
		workers = []*schedule.Worker{s.w}
	}
	for ; d > 0; d -= step {
		s.clock.Add(min(step, d))
		for _, w := range workers {
			w.Once(s.ctx)
		}
		time.Sleep(4 * time.Millisecond)
		for end := time.Now().Add(60 * time.Millisecond); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
			starting := 0
			if err := s.store.InTenant(s.ctx, s.tenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(s.ctx, `SELECT count(*)::int FROM schedule_firings WHERE status IN ('due', 'starting') AND lease_token IS NOT NULL`).Scan(&starting)
			}); err != nil || starting == 0 {
				break
			}
		}
	}
}

// steps is pass for work that ends at every step: nothing is in hand when the clock moves on, so what is counted does not depend on the machine.
func (s *schedules) steps(d, step time.Duration) {
	s.t.Helper()
	for ; d > 0; d -= step {
		s.w.Wait()
		s.clock.Add(min(step, d))
		s.w.Once(s.ctx)
	}
	s.w.Wait()
}

// item is a run's item: its title's state and its version.
func (s *schedules) items(who string) map[string]workspace.InboxItem {
	s.t.Helper()
	out := map[string]workspace.InboxItem{}
	raw, _ := json.Marshal(s.must(200, "GET", "/v1/workspaces/us-ops/inbox?status=all&limit=200", who, nil)["items"])
	var items []workspace.InboxItem
	if err := json.Unmarshal(raw, &items); err != nil {
		s.t.Fatal(err)
	}
	for _, it := range items {
		out[it.Title] = it
	}
	return out
}

func (s *schedules) titles(who string) string {
	return strings.Join(slices.Sorted(maps.Keys(s.items(who))), "\n")
}

// A whole firing: due, started with the member's own words, followed, ended, and open to the member as every conversation of theirs.
func TestAScheduleRuns(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	words := "看看 <late> & \u2028 orders \"now\""
	raw, _ := json.Marshal(map[string]string{"message": words})
	sc, _, err := s.store.CreateSchedule(context.Background(), s.tenantA, postgres.NewSchedule{WorkspaceID: s.ws, Subject: "bob", App: "orders", Action: "order.review", Request: strings.Repeat("0", 64), Name: "晨报",
		Input: raw, Rule: daily("12:00")}, postgres.DefaultScheduleLimits)
	if err != nil || sc.NextDue == nil || !sc.NextDue.Equal(time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", sc, err)
	}
	s.pass(59*time.Minute, 10*time.Minute)
	if len(s.agents.Runs()) != 0 || s.firings("bob", sc.ID) != "" {
		t.Fatal("it ran before its time")
	}
	s.pass(time.Minute, time.Minute)
	s.becomes("bob", sc.ID, "running")
	run := s.agents.Runs()[0]
	if run.Message != words || !run.Unattended || run.Owner != "bob" || run.Agent != "order-assistant" || !strings.HasPrefix(run.Thread, "sch_") || run.ID != "ws_"+strings.TrimPrefix(run.Thread, "sch_") {
		t.Errorf("what idp-host was sent: %+v", run)
	}
	s.until("the item", func() bool { return s.titles("bob") == "晨报 · 12月31日 12:00 — running" })
	// the member opens it, from the list too
	if got := s.must(200, "GET", "/v1/workspaces/us-ops/runs/"+run.ID, "bob", nil); got["runId"] != run.ID {
		t.Errorf("the run: %v", got)
	}
	s.must(404, "GET", "/v1/workspaces/us-ops/runs/"+run.ID, "carol", nil)
	s.agents.Finish(run.ID, "Two orders are late.")
	s.becomes("bob", sc.ID, "done")
	it, ok := s.items("bob")["晨报 · 12月31日 12:00 — finished"]
	if !ok || it.Summary != "Two orders are late." || it.Version != 2 {
		t.Errorf("the item: %s %+v", s.titles("bob"), it)
	}
	if got := s.get("bob", sc.ID); got.NextDue == nil || !got.NextDue.Equal(time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC)) || got.Last == nil || got.Last.RunID != run.ID || got.Last.ThreadID != run.Thread {
		t.Errorf("the schedule after it: %+v", got)
	}
	if got := s.asOwner(`SELECT status || ' ' || app_version || ' ' || idempotency_key FROM action_invocations`); got != "succeeded 1.2.0 schedule:"+s.get("bob", sc.ID).Last.ID {
		t.Errorf("the record: %q", got)
	}
	s.counted(map[string]int{"running": 1, "done": 1})
	if strings.Contains(s.log.String(), "late") && strings.Contains(s.log.String(), words) {
		t.Error("the log has what the member asked")
	}
}

// T3: what is asked anew before every start. Nothing is sent, the schedule is paused where it cannot go on by itself, and the member reads why.
func TestNothingIsSentForSomebodyWhoMayNot(t *testing.T) {
	const paused, notRun = "晨报 · 12月31日 12:00 — paused", "晨报 · 12月31日 12:00 — not run"
	publish := func(s *schedules, version, manifest string) {
		s.must(201, "POST", "/api/v1/apps", "alice", manifest)
		s.must(200, "PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", map[string]any{"version": version, "config": map[string]any{"region": "us"}})
	}
	user := func(s *schedules, f func(u *scheduletest.User)) {
		u := scheduletest.User{Name: "bob", Sub: "sub-of-bob", Tenant: s.tenantA, Roles: []string{authorization.RoleMember}}
		f(&u)
		s.idp.Put(u)
	}
	for _, c := range []struct {
		name   string
		change func(s *schedules)
		firing string
		code   string // the schedule's; "" = it goes on
		item   string // "" = none of the firing's (a grant that is gone has one of its own)
	}{
		{"the account is disabled", func(s *schedules) { user(s, func(u *scheduletest.User) { u.Disabled = true }) }, "skipped/grant_refused", "grant_refused", ""},
		{"the consent is withdrawn", func(s *schedules) { s.idp.Withdraw("bob") }, "skipped/grant_refused", "grant_refused", ""},
		{"the role of this service is taken away", func(s *schedules) { user(s, func(u *scheduletest.User) { u.Roles = []string{"something-else"} }) }, "skipped/forbidden", "forbidden", paused},
		{"they are another tenant's now", func(s *schedules) { user(s, func(u *scheduletest.User) { u.Tenant = s.tenantB }) }, "skipped/grant_refused", "grant_refused", ""},
		{"they left the workspace", func(s *schedules) {
			s.must(204, "DELETE", "/api/v1/workspaces/us-ops/members/bob", "alice", nil)
		}, "skipped/not_member", "not_member", ""}, // who is not in the workspace has no inbox there
		{"an administrator holds them", func(s *schedules) {
			if _, err := s.store.HoldSchedules(context.Background(), s.tenantA, "bob", true, "alice"); err != nil {
				s.t.Fatal(err)
			}
		}, "skipped/held", "", notRun},
		{"the app is not installed", func(s *schedules) {
			s.must(204, "DELETE", "/api/v1/workspaces/us-ops/installations/orders", "alice", nil)
		}, "skipped/app_gone", "app_gone", paused},
		{"its release is revoked", func(s *schedules) {
			s.must(200, "POST", "/api/v1/apps/orders/1.2.0/revoke", "alice", map[string]any{"reason": "x"})
		}, "skipped/app_revoked", "app_revoked", paused},
		{"the action may not run on its own any more", func(s *schedules) {
			publish(s, "1.3.0", strings.Replace(scheduledManifest("1.3.0"), `"schedulable": true, `, "", 1))
		}, "skipped/not_schedulable", "not_schedulable", paused},
		{"the action wants a role", func(s *schedules) {
			publish(s, "1.3.0", strings.Replace(scheduledManifest("1.3.0"), `"schedulable": true, `, `"schedulable": true, "roles": ["auditor"], `, 1))
		}, "skipped/forbidden", "forbidden", paused},
		{"the action takes other input", func(s *schedules) {
			publish(s, "1.3.0", strings.Replace(scheduledManifest("1.3.0"), `"required": ["message"], "properties": {`, `"required": ["message", "depth"], "properties": {"depth": {"type": "integer"}, `, 1))
		}, "skipped/invalid_input", "invalid_input", paused},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			s.consent("bob", "s1")
			sc := s.make("bob", "晨报", "12:00")
			s.pass(59*time.Minute, 59*time.Minute)
			// the change comes after the firing was registered, which is as late as it can
			s.agents.Set(func(k *scheduletest.HostKnobs) {})
			s.clock.Add(time.Minute)
			if _, _, err := s.store.RegisterFirings(context.Background(), s.tenantA, 10, schedule.Late); err != nil {
				t.Fatal(err)
			}
			c.change(s)
			s.w.Once(s.ctx)
			s.becomes("bob", sc.ID, c.firing)
			if n := s.agents.Asked("/runs"); n != 0 {
				t.Errorf("idp-host was asked: %v", s.agents.Requests)
			}
			got := s.get("bob", sc.ID)
			if got.PausedCode != c.code || (got.Status == workspace.SchedulePaused) != (c.code != "") {
				t.Errorf("the schedule: %s %q", got.Status, got.PausedCode)
			}
			if c.item != "" {
				it, ok := s.items("bob")[c.item]
				want := workspace.ScheduleSentence(strings.TrimPrefix(c.firing, "skipped/"))
				if !ok || it.Kind != workspace.ItemNotification || it.Summary != want || want == "" {
					t.Errorf("the inbox: %q %+v", s.titles("bob"), it)
				}
			}
			if s.asOwner(`SELECT count(*)::int FROM action_invocations`) != "0" {
				t.Error("something that never ran is recorded as an invocation")
			}
			// and it does not try again by itself
			s.pass(time.Hour, 5*time.Minute)
			if n := s.agents.Asked("/runs"); n != 0 {
				t.Errorf("an hour later idp-host was asked: %v", s.agents.Requests)
			}
		})
	}
}

// stalled is a worker whose request to idp-host hangs: no lease of its is renewed while the test's clock goes on, as if its process stood still. The
// returned function lets it go on.
func (s *schedules) stalled(before bool) (w *schedule.Worker, reached chan struct{}, wake func()) {
	w = s.worker()
	reached, hang := make(chan struct{}), make(chan struct{})
	var first sync.Once
	wait := func() {
		here := false
		first.Do(func() { here = true })
		if here {
			close(reached)
			<-hang
		}
	}
	s.agents.Set(func(k *scheduletest.HostKnobs) {
		if before {
			k.Before = wait
		} else {
			k.After = func(scheduletest.Run) { wait() }
		}
	})
	w.After = func(time.Duration) <-chan time.Time { return nil }
	var once sync.Once
	wake = func() { once.Do(func() { close(hang) }) }
	s.t.Cleanup(wake)
	return w, reached, wake
}

// T3, T18: what changes while a start is under way, at the latest moment there is: the member's credential is being asked for, everything before it was in
// order. The places and the member's own row are looked at once more after it.
func TestWhatChangesWhileAStartIsUnderWay(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(s *schedules, id string) error
		firing string
	}{
		{"an administrator holds them", func(s *schedules, id string) error {
			_, err := s.store.HoldSchedules(context.Background(), s.tenantA, "bob", true, "alice")
			return err
		}, "skipped/held"},
		{"they pause it", func(s *schedules, id string) error {
			return s.change("bob", id, postgres.ScheduleChange{Status: workspace.SchedulePaused}, postgres.DefaultScheduleLimits)
		}, "skipped/paused"},
		{"they delete it", func(s *schedules, id string) error {
			return s.store.DeleteSchedule(context.Background(), s.tenantA, s.ws, "bob", id)
		}, "skipped/deleted"},
		{"they stop the consent", func(s *schedules, id string) error {
			_, err := s.store.WithdrawGrant(context.Background(), s.tenantA, "bob", "stopped")
			return err
		}, "skipped/no_grant"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			s.consent("bob", "s1")
			sc := s.make("bob", "晨报", "12:00")
			var once sync.Once
			var err error
			s.idp.Set(func(k *scheduletest.Knobs) { k.Before = func() { once.Do(func() { err = c.change(s, sc.ID) }) } })
			s.clock.Add(time.Hour)
			s.w.Once(s.ctx)
			at := func() string { return s.asOwner(`SELECT status || '/' || coalesce(code, '') FROM schedule_firings`) }
			s.until("the start is over", func() bool { return at() != "due/" && at() != "starting/" }) // not until nothing is in hand: a run that was started all the same would go on
			if err != nil {
				t.Fatal(err)
			}
			if got := at(); got != c.firing {
				t.Errorf("the firing: %s", got)
			}
			if n := s.agents.Asked("/runs"); n != 0 {
				t.Errorf("idp-host was asked: %v", s.agents.Requests)
			}
		})
	}
}

// T5, T10: whatever step a worker stops at, there is one run, it is the member's to open, and what is recorded is what was sent.
func TestAStartThatIsTakenOver(t *testing.T) {
	for _, c := range []struct {
		name      string
		before    bool // it stops before idp-host has seen the request
		meanwhile func(s *schedules)
		version   string
	}{
		{"idp-host has the run and nobody wrote it down", false, func(*schedules) {}, "1.2.0"},
		{"and a new release came in between", false, func(s *schedules) {
			s.must(201, "POST", "/api/v1/apps", "alice", strings.Replace(scheduledManifest("1.3.0"), `"schedulable": true, `, "", 1))
			s.must(200, "PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", map[string]any{"version": "1.3.0", "config": map[string]any{"region": "us"}})
		}, "1.2.0"},
		{"and every place is taken in between", false, func(s *schedules) {
			s.agents.Set(func(k *scheduletest.HostKnobs) { k.Quota = 1 })
			s.owner(`INSERT INTO schedule_firings (id, tenant_id, workspace_id, subject, schedule_id, due_at, origin, status, call, run_id, thread_id, not_before, started_at, lease_token, lease_until, created_at, updated_at)
				SELECT gen_random_uuid(), tenant_id, workspace_id, 'carol', gen_random_uuid(), due_at, 'time', 'running', call, 'ws_' || repeat('a', 32), 'sch_' || repeat('a', 32), now(), now(), gen_random_uuid(), '2030-01-01', now(), now() FROM schedule_firings LIMIT 1`)
			for _, w := range s.all {
				w.Limits.ActivePerMember, w.Limits.ActivePerTenant, w.Limits.StartsPerDay = 1, 1, 1
			}
		}, "1.2.0"},
		{"idp-host has not seen it", true, func(*schedules) {}, "1.2.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			s.consent("bob", "s1")
			sc := s.make("bob", "晨报", "12:00")
			a, reached, wake := s.stalled(c.before)
			s.clock.Add(time.Hour)
			a.Once(s.ctx)
			<-reached
			c.meanwhile(s)
			b := s.worker()
			if c.name[:3] == "and" {
				b.Limits = a.Limits
			}
			s.pass(45*time.Second, 5*time.Second, b)
			if got := s.firings("bob", sc.ID); got != "starting" || s.agents.Asked("GET /v1/runs/") != 0 {
				t.Fatalf("somebody took it while it was the first one's: %s %v", got, s.agents.Requests)
			}
			s.pass(20*time.Second, 5*time.Second, b)
			s.becomes("bob", sc.ID, "running")
			if made := s.agents.Runs(); len(made) != 1 {
				t.Fatalf("%d runs", len(made))
			}
			s.until("the run's item", func() bool { return s.titles("bob") != "" })
			mark := s.asOwner(`SELECT lease_token || ' ' || updated_at FROM schedule_firings WHERE subject = 'bob'`)
			items := s.titles("bob")
			wake() // the first one wakes up, long after its lease was taken
			a.Wait()
			if got := s.asOwner(`SELECT lease_token || ' ' || updated_at FROM schedule_firings WHERE subject = 'bob'`); got != mark || s.titles("bob") != items {
				t.Errorf("the one that stood still wrote: %s, was %s; %s", got, mark, s.titles("bob"))
			}
			made := s.agents.Runs()
			if len(made) != 1 {
				t.Fatalf("%d runs after it woke up", len(made))
			}
			if got := s.asOwner(`SELECT app_version FROM action_invocations`); got != c.version {
				t.Errorf("recorded with the release %q, sent was %s", got, c.version)
			}
			s.must(200, "GET", "/v1/workspaces/us-ops/runs/"+made[0].ID, "bob", nil)
			s.agents.Finish(made[0].ID, "ok")
			s.becomes("bob", sc.ID, "done")
			s.counted(map[string]int{"running": 1, "done": 1})
		})
	}
}

// T5: every write of a worker is under its mark. One whose lease was taken changes nothing, at whatever step it wakes up, and a firing that has ended does
// not end again.
func TestNothingIsWrittenWithoutTheMark(t *testing.T) {
	s := newSchedules(t)
	ctx := context.Background()
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	s.clock.Add(time.Hour)
	if _, _, err := s.store.RegisterFirings(ctx, s.tenantA, 10, schedule.Late); err != nil {
		t.Fatal(err)
	}
	claim := func() *postgres.Firing {
		got, err := s.store.ClaimFirings(ctx, s.tenantA, 10, time.Minute)
		if err != nil || len(got) != 1 {
			t.Fatalf("%v %v", got, err)
		}
		return got[0]
	}
	asleep := claim()
	if got, err := s.store.ClaimFirings(ctx, s.tenantA, 10, time.Minute); err != nil || len(got) != 0 {
		t.Fatalf("taken while it was somebody's: %v %v", got, err)
	}
	s.clock.Add(time.Minute)
	awake := claim()
	all := func() string {
		return s.asOwner(`SELECT f::text FROM schedule_firings f`) + s.asOwner(`SELECT s::text FROM schedules s`) + s.asOwner(`SELECT i::text FROM inbox_items i`) + s.asOwner(`SELECT i::text FROM action_invocations i`)
	}
	call := postgres.FiringCall{Name: "晨报", TZ: "Asia/Shanghai", App: "orders", AppVersion: "1.2.0", Action: "order.review", Target: workspace.Target{Kind: workspace.TargetHostRun, Agent: "order-assistant"}, InputDigest: "sha256:" + strings.Repeat("0", 64)}
	for _, step := range []struct {
		name string
		do   func(f *postgres.Firing) error
	}{
		{"the lease", func(f *postgres.Firing) error { return s.store.KeepFiring(ctx, f, time.Minute, 7) }},
		{"its place", func(f *postgres.Firing) error {
			verdict, err := s.store.ReserveFiring(ctx, f, call, postgres.DefaultScheduleLimits)
			if err == nil && verdict != postgres.Reserved {
				err = fmt.Errorf("the verdict %q", verdict)
			}
			return err
		}},
		{"that it started", func(f *postgres.Firing) error {
			return s.store.StartedFiring(ctx, f, workspace.Invocation{ID: f.ID, WorkspaceID: f.WorkspaceID, Subject: f.Subject, App: "orders", AppVersion: "1.2.0", Action: "order.review", InputDigest: call.InputDigest,
				Target: call.Target, Status: workspace.InvocationSucceeded, Result: json.RawMessage(`{}`)})
		}},
		{"its item", func(f *postgres.Firing) error {
			_, _, err := s.store.PutItem(ctx, s.tenantA, s.ws, "workspace", postgres.ItemInput{ExternalRef: "run:" + f.RunID, Kind: workspace.ItemNotification, Title: "of " + f.Lease, Ref: workspace.Ref{System: "host", Kind: "run", ID: f.RunID},
				Assignees: workspace.Assignees{Subjects: []string{"bob"}}, Lease: f.LeaseOf()})
			return err
		}},
		{"its end", func(f *postgres.Firing) error {
			return s.store.EndFiring(ctx, f, postgres.FiringEnd{Status: workspace.FiringFailed, Code: workspace.FiringRunFailed, Counts: true})
		}},
	} {
		before := all()
		if err := step.do(asleep); err != postgres.ErrLeaseLost || all() != before {
			t.Errorf("%s was written without the mark: %v", step.name, err)
		}
		if err := s.store.PutBack(ctx, asleep, s.clock.Now(), true); err != postgres.ErrLeaseLost || all() != before {
			t.Errorf("it was put back without the mark, before %s: %v", step.name, err)
		}
		if err := step.do(awake); err != nil || all() == before {
			t.Errorf("%s, under the mark: %v", step.name, err)
		}
	}
	before := all()
	if err := s.store.EndFiring(ctx, awake, postgres.FiringEnd{Status: workspace.FiringFailed, Counts: true}); err != postgres.ErrLeaseLost || all() != before {
		t.Errorf("it ended twice: %v", err)
	}
	if got := s.get("bob", sc.ID); got.Failures != 1 {
		t.Errorf("%d failures of one", got.Failures)
	}
}

// T5: a worker stands still while it asks for the member's credential, and the firing is somebody else's when it wakes up.
func TestAWorkerThatStoodStillBeforeItsStart(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	reached, hang := make(chan struct{}), make(chan struct{})
	var first, once sync.Once
	wake := func() { once.Do(func() { close(hang) }) }
	t.Cleanup(wake)
	s.idp.Set(func(k *scheduletest.Knobs) {
		k.Before = func() {
			here := false
			first.Do(func() { here = true })
			if here {
				close(reached)
				<-hang
			}
		}
	})
	a, b := s.worker(), s.worker()
	a.After = func(time.Duration) <-chan time.Time { return nil }
	s.clock.Add(time.Hour)
	a.Once(s.ctx)
	<-reached
	s.pass(65*time.Second, 5*time.Second, b)
	s.becomes("bob", sc.ID, "running")
	s.until("the run's item", func() bool { return s.titles("bob") != "" })
	mark := s.asOwner(`SELECT lease_token || ' ' || attempts || ' ' || started_at FROM schedule_firings`)
	wake()
	a.Wait()
	if got := s.asOwner(`SELECT lease_token || ' ' || attempts || ' ' || started_at FROM schedule_firings`); got != mark {
		t.Errorf("it wrote: %s, was %s", got, mark)
	}
	if made := s.agents.Runs(); len(made) != 1 || s.agents.Asked("POST /v1/agents/") != 1 || s.agents.Asked("/cancel") != 0 {
		t.Errorf("%d runs: %v", len(made), s.agents.Requests)
	}
	if s.state("bob") != workspace.GrantActive {
		t.Errorf("the grant is %s", s.state("bob"))
	}
}

// T5: several replicas look at the same moment, again and again.
func TestTwoWorkersStartEachRunOnce(t *testing.T) {
	s := newSchedules(t)
	s.agents.Set(func(k *scheduletest.HostKnobs) { k.Autorun = true })
	workers := []*schedule.Worker{s.w, s.worker(), s.worker()}
	for _, w := range workers {
		w.Limits.ActivePerMember, w.Limits.ActivePerTenant = 20, 20
	}
	var made []*workspace.Schedule
	for _, who := range []string{"bob", "carol"} {
		s.consent(who, "s-"+who)
		for i := range 6 {
			made = append(made, s.make(who, fmt.Sprintf("n%d", i), "12:00"))
		}
	}
	s.clock.Add(time.Hour)
	for range 6 {
		var all sync.WaitGroup
		for _, w := range workers {
			all.Go(func() { w.Once(s.ctx) })
		}
		all.Wait()
		s.clock.Add(5 * time.Second)
	}
	for i, sc := range made {
		s.becomes([]string{"bob", "carol"}[i/6], sc.ID, "done")
	}
	if n := s.agents.Asked("POST /v1/agents/"); n != 12 || len(s.agents.Runs()) != 12 {
		t.Errorf("%d creations and %d runs for 12 firings", n, len(s.agents.Runs()))
	}
	if got := s.asOwner(`SELECT count(*)::int || ' ' || count(DISTINCT idempotency_key)::int FROM action_invocations`); got != "12 12" {
		t.Errorf("invocations: %s", got)
	}
}

// What idp-host answers to a creation, and what becomes of it.
func TestWhatIdpHostAnswersToAStart(t *testing.T) {
	always := func(status int, body string) func(int) (int, string) {
		return func(int) (int, string) { return status, body }
	}
	for _, c := range []struct {
		name     string
		create   func(int) (int, string)
		firing   string // after more than an hour
		tries    int    // at least
		failures int
	}{
		{"it has no room", always(429, `{"error":{"code":"QUOTA_EXCEEDED","message":"x"}}`), "skipped/busy", 5, 0},
		{"it is not there", always(503, `{}`), "failed/unavailable", 5, 0},
		{"it does not know the option", always(422, `{"error":{"code":"INVALID","message":"x"}}`), "failed/refused", 1, 0},
		{"it has no release", always(404, `{"error":{"code":"NOT_FOUND","message":"x"}}`), "failed/refused", 1, 0},
		{"it could not exchange, or not reach who does", always(403, `{"error":{"code":"DELEGATION_REFUSED","message":"x"}}`), "failed/refused", 5, 0},
		{"it does not let the member", always(403, `{"error":{"code":"FORBIDDEN","message":"x"}}`), "failed/refused", 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			s.consent("bob", "s1")
			sc := s.make("bob", "晨报", "12:00")
			s.agents.Set(func(k *scheduletest.HostKnobs) { k.Create = c.create })
			s.pass(time.Hour, time.Hour)
			s.until("an answer", func() bool { return s.agents.Asked("POST /v1/agents/") > 0 })
			step := 30 * time.Second
			if c.tries == 1 {
				step = 10 * time.Minute
			}
			s.steps(50*time.Minute, step)
			if c.tries > 1 && s.firings("bob", sc.ID) != map[bool]string{true: "due", false: "starting"}[strings.HasSuffix(c.firing, "busy")] {
				t.Errorf("within the hour: %s", s.firings("bob", sc.ID))
			}
			s.steps(15*time.Minute, step)
			s.becomes("bob", sc.ID, c.firing)
			if n := s.agents.Asked("POST /v1/agents/"); n < c.tries || c.tries == 1 && n != 1 || n > 60 {
				t.Errorf("%d tries", n)
			}
			if got := s.get("bob", sc.ID); got.Failures != c.failures || got.Status != workspace.ScheduleActive {
				t.Errorf("%d failures counted, %s", got.Failures, got.Status)
			}
			if s.asOwner(`SELECT count(*)::int FROM action_invocations`) != "0" {
				t.Error("a start that failed left a record")
			}
			if _, ok := s.items("bob")["晨报 · 12月31日 12:00 — not run"]; !ok {
				t.Errorf("the inbox: %q", s.titles("bob"))
			}
		})
	}
	t.Run("it refuses, and cannot say whether it has the run", func(t *testing.T) {
		s := newSchedules(t)
		s.consent("bob", "s1")
		sc := s.make("bob", "晨报", "12:00")
		s.agents.Set(func(k *scheduletest.HostKnobs) {
			k.Create = func(int) (int, string) {
				s.agents.Knobs.Down = true // called under its lock
				return 403, `{"error":{"code":"FORBIDDEN","message":"x"}}`
			}
		})
		s.clock.Add(time.Hour)
		s.w.Once(s.ctx)
		s.w.Wait()
		if got := s.firings("bob", sc.ID); got != "starting" || s.get("bob", sc.ID).Failures != 0 {
			t.Errorf("it is over: %s, %d failures", got, s.get("bob", sc.ID).Failures)
		}
		s.agents.Set(func(k *scheduletest.HostKnobs) { k.Create, k.Down = nil, false })
		s.pass(time.Minute, 15*time.Second)
		s.becomes("bob", sc.ID, "running")
	})
	t.Run("its answer is lost", func(t *testing.T) {
		s := newSchedules(t)
		s.consent("bob", "s1")
		sc := s.make("bob", "晨报", "12:00")
		s.agents.Set(func(k *scheduletest.HostKnobs) { k.Lost = true })
		s.pass(time.Hour, time.Hour)
		s.becomes("bob", sc.ID, "running")
		if len(s.agents.Runs()) != 1 || s.agents.Asked("POST /v1/agents/") != 1 {
			t.Errorf("%v", s.agents.Requests)
		}
	})
}

// T12: five minutes without the identity provider, or without idp-host, and then one run.
func TestAnOutageOfFiveMinutes(t *testing.T) {
	for _, c := range []struct {
		name string
		down func(s *schedules, down bool)
	}{
		{"the identity provider", func(s *schedules, down bool) { s.idp.Set(func(k *scheduletest.Knobs) { k.Down = down }) }},
		{"an identity provider that is not well", func(s *schedules, down bool) {
			s.idp.Set(func(k *scheduletest.Knobs) { k.Status = map[bool]int{true: 503}[down] })
		}},
		{"idp-host", func(s *schedules, down bool) {
			s.agents.Set(func(k *scheduletest.HostKnobs) { k.Down = down })
		}},
		{"the exchange", func(s *schedules, down bool) { s.idp.Set(func(k *scheduletest.Knobs) { k.ExchangeFails = down }) }},
		{"idp-host cannot exchange", func(s *schedules, down bool) {
			s.agents.Set(func(k *scheduletest.HostKnobs) {
				k.Create = nil
				if down {
					k.Create = func(int) (int, string) { return 403, `{"error":{"code":"DELEGATION_REFUSED","message":"x"}}` }
				}
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			s.consent("bob", "s1")
			sc := s.make("bob", "晨报", "12:00")
			s.pass(59*time.Minute, 59*time.Minute)
			c.down(s, true)
			s.pass(6*time.Minute, 5*time.Second)
			if len(s.agents.Runs()) != 0 || s.state("bob") != workspace.GrantActive {
				t.Fatalf("%d runs, the grant is %s", len(s.agents.Runs()), s.state("bob"))
			}
			c.down(s, false)
			s.pass(3*time.Minute, 5*time.Second)
			s.becomes("bob", sc.ID, "running")
			if made := s.agents.Runs(); len(made) != 1 {
				t.Errorf("%d runs", len(made))
			}
			if got := s.titles("bob"); got != "晨报 · 12月31日 12:00 — running" {
				t.Errorf("the inbox: %q", got)
			}
		})
	}
}

// T6: the service was not there for three days.
func TestAfterThreeDaysAway(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	early, late := s.make("bob", "early", "12:00"), s.make("bob", "late", "10:30")
	s.clock.Add(72 * time.Hour) // 11:00, three days later: 10:30 is half an hour ago, 12:00 nearly a day
	s.w.Once(s.ctx)
	s.becomes("bob", late.ID, "running")
	s.becomes("bob", early.ID, "skipped/missed")
	s.pass(10*time.Minute, time.Minute)
	if n := len(s.agents.Runs()); n != 1 {
		t.Errorf("%d runs after three days", n)
	}
	if got := s.get("bob", early.ID); got.NextDue == nil || !got.NextDue.Equal(time.Date(2027, 1, 3, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("the next time: %v", got.NextDue)
	}
	it, ok := s.items("bob")["early · 1月2日 12:00 — not run"]
	if !ok || it.Summary != workspace.ScheduleSentence("missed") {
		t.Errorf("the inbox: %q", s.titles("bob"))
	}
	s.counted(map[string]int{"skipped/missed": 1, "running": 1})
}

// T6: a firing that was registered in time, and lay there for more than an hour because nobody was there to start it. It is not started any more; what an
// earlier try has started is.
func TestAFiringThatLayThereForAnHour(t *testing.T) {
	for _, c := range []struct {
		name   string
		before func(s *schedules)
		runs   int
		firing string
	}{
		{"nobody tried", func(s *schedules) {
			if _, _, err := s.store.RegisterFirings(context.Background(), s.tenantA, 10, schedule.Late); err != nil {
				s.t.Fatal(err)
			}
		}, 0, "skipped/missed"},
		{"idp-host did not answer", func(s *schedules) {
			s.agents.Set(func(k *scheduletest.HostKnobs) { k.Down = true })
			s.w.Once(s.ctx)
			s.w.Wait()
			s.agents.Set(func(k *scheduletest.HostKnobs) { k.Down = false })
		}, 0, "failed/unavailable"},
		{"idp-host had the run, and could not be asked", func(s *schedules) {
			s.agents.Set(func(k *scheduletest.HostKnobs) {
				k.Lost = true
				k.After = func(scheduletest.Run) { s.agents.Set(func(k *scheduletest.HostKnobs) { k.Down = true }) }
			})
			s.w.Once(s.ctx)
			s.w.Wait()
			s.agents.Set(func(k *scheduletest.HostKnobs) { *k = scheduletest.HostKnobs{Now: s.clock.Now} })
		}, 1, "running"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			s.consent("bob", "s1")
			sc := s.make("bob", "晨报", "12:00")
			s.clock.Add(time.Hour)
			c.before(s)
			tried := s.agents.Asked("POST /v1/agents/")
			s.clock.Add(time.Hour)
			s.w.Once(s.ctx)
			s.becomes("bob", sc.ID, c.firing)
			if made := s.agents.Runs(); len(made) != c.runs || s.agents.Asked("POST /v1/agents/") != tried {
				t.Errorf("%d runs: %v", len(made), s.agents.Requests)
			}
		})
	}
}

// T17: runs that wait for a confirmation hold their places; the others wait, and other people do not.
func TestRunsThatWaitHoldTheirPlaces(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	s.consent("carol", "s2")
	var ids []string
	for i := range 6 {
		ids = append(ids, s.make("bob", fmt.Sprintf("n%d", i), "12:00").ID)
	}
	s.pass(time.Hour, time.Hour)
	s.until("two runs", func() bool { return len(s.agents.Runs()) == 2 })
	for _, r := range s.agents.Runs() {
		s.agents.Wait(r.ID, "orders__refund", s.clock.Now().Add(24*time.Hour))
	}
	s.pass(20*time.Minute, 5*time.Second)
	if n := len(s.agents.Runs()); n != 2 {
		t.Fatalf("%d runs of a member at the same time", n)
	}
	s.until("both wait", func() bool { return strings.Count(s.titles("bob"), "— awaiting confirmation") == 2 })
	other := s.make("carol", "hers", "12:21")
	s.pass(time.Minute, 5*time.Second)
	s.becomes("carol", other.ID, "running")
	s.must(201, "POST", invokePath, "carol", askTheHost) // and she asks something herself
	// one is confirmed and ends: the next one starts, at once and still within its hour
	first := s.agents.Runs()[0]
	s.agents.Confirm(first.ID)
	s.agents.Finish(first.ID, "Refunded.")
	s.pass(30*time.Second, 5*time.Second)
	s.until("the third", func() bool { return len(s.agents.Runs()) == 5 })
	s.agents.Wait(s.agents.Runs()[4].ID, "orders__refund", s.clock.Now().Add(24*time.Hour))
	s.pass(45*time.Minute, 5*time.Second)
	var ended []string
	for _, id := range ids {
		ended = append(ended, s.firings("bob", id))
	}
	slices.Sort(ended)
	if got := strings.Join(ended, " "); got != "done running running skipped/busy skipped/busy skipped/busy" {
		t.Errorf("after an hour: %s", got)
	}
}

// T15: a run is followed over three breaks and by two replicas, and its item goes from running to finished with nothing in between.
func TestARunIsFollowedByAnotherReplica(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	actx, kill := context.WithCancel(s.ctx)
	defer kill()
	a, b := s.worker(), s.worker()
	s.clock.Add(time.Hour)
	a.Once(actx)
	s.becomes("bob", sc.ID, "running")
	run := s.agents.Runs()[0]
	for range 3 {
		s.until("a stream", func() bool { return s.agents.Streaming() == 1 })
		s.agents.Emit(run.ID, `{"type":"STATE_DELTA"}`)
		asked := s.agents.Asked("/events")
		s.agents.CutStreams()
		s.pass(20*time.Second, 5*time.Second, b)
		s.until("the next stream", func() bool { return s.agents.Asked("/events") > asked })
	}
	s.pass(30*time.Second, 5*time.Second, b) // the lease is renewed: b has not taken it
	if got := s.asOwner(`SELECT last_event FROM schedule_firings`); got != "4" {
		t.Errorf("followed to %s", got)
	}
	kill() // this one ends in order: it gives the firing up at once
	a.Wait()
	from := s.agents.Asked("/events?after=4")
	b.Once(s.ctx)
	s.until("the other one reads on", func() bool { return s.agents.Asked("/events?after=4") > from })
	s.agents.Finish(run.ID, "Two orders are late.")
	s.becomes("bob", sc.ID, "done")
	it, ok := s.items("bob")["晨报 · 12月31日 12:00 — finished"]
	if !ok || it.Version != 2 || it.Summary != "Two orders are late." {
		t.Errorf("the item: %q %+v", s.titles("bob"), it)
	}
	if len(s.agents.Runs()) != 1 || s.asOwner(`SELECT count(*)::int FROM action_invocations`) != "1" {
		t.Error("more than one run")
	}
}

// T5: a worker that cannot reach its lease goes on reading the run's events. Its first word in the inbox after the firing was taken from it is refused, and
// is its last.
func TestAFollowerThatLostItsRunStops(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	a, b := s.worker(), s.worker()
	a.After = func(time.Duration) <-chan time.Time { return nil } // its clock stands still: it renews nothing
	s.clock.Add(time.Hour)
	a.Once(s.ctx)
	s.becomes("bob", sc.ID, "running")
	run := s.agents.Runs()[0]
	s.until("a stream", func() bool { return s.agents.Streaming() == 1 })
	s.pass(time.Minute, 10*time.Second, b)
	s.until("both read it", func() bool { return s.agents.Streaming() == 2 })
	s.agents.Wait(run.ID, "orders__refund", s.clock.Now().Add(time.Hour))
	gone := make(chan struct{})
	go func() { a.Wait(); close(gone) }()
	select {
	case <-gone:
	case <-time.After(8 * time.Second):
		t.Error("the one that lost it goes on")
	}
	s.until("it waits", func() bool { return s.titles("bob") == "晨报 · 12月31日 12:00 — awaiting confirmation" })
	s.agents.Confirm(run.ID)
	s.agents.Finish(run.ID, "Refunded.")
	s.becomes("bob", sc.ID, "done")
	if s.agents.Asked("/cancel") != 0 || len(s.agents.Runs()) != 1 {
		t.Errorf("%v", s.agents.Requests)
	}
}

// T15, the last part: the run waits for its member when its follower goes, and the next one shows it.
func TestARunIsTakenOverWhileItWaits(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	a := s.worker()
	actx, kill := context.WithCancel(s.ctx)
	defer kill()
	s.clock.Add(time.Hour)
	a.Once(actx)
	s.becomes("bob", sc.ID, "running")
	run := s.agents.Runs()[0]
	s.until("a stream", func() bool { return s.agents.Streaming() == 1 })
	kill()
	a.Wait()
	s.agents.Wait(run.ID, "orders__refund", s.clock.Now().Add(time.Hour))
	s.w.Once(s.ctx)
	s.until("it waits", func() bool { return s.titles("bob") == "晨报 · 12月31日 12:00 — awaiting confirmation" })
	s.agents.Confirm(run.ID)
	s.until("it goes on", func() bool { return s.titles("bob") == "晨报 · 12月31日 12:00 — running" })
	s.agents.Finish(run.ID, "Refunded.")
	s.becomes("bob", sc.ID, "done")
}

// The credential of a run is renewed at half of its life, and what idp-host answers otherwise is no word about the grant.
func TestARunsCredentialIsRenewed(t *testing.T) {
	start := func(t *testing.T, set func(k *scheduletest.HostKnobs)) (*schedules, *workspace.Schedule, func() scheduletest.Run) {
		s := newSchedules(t)
		s.consent("bob", "s1")
		s.agents.Set(set)
		sc := s.make("bob", "晨报", "12:00")
		s.pass(time.Hour, time.Hour)
		s.becomes("bob", sc.ID, "running")
		return s, sc, func() scheduletest.Run { return s.agents.Runs()[0] }
	}
	t.Run("at half of its life", func(t *testing.T) {
		s, sc, run := start(t, func(k *scheduletest.HostKnobs) {})
		s.until("the first", func() bool { return len(run().TopUps) == 1 })
		s.pass(26*time.Minute, 5*time.Second)
		s.until("five more", func() bool { return len(run().TopUps) == 6 })
		for i, at := range run().TopUps[1:] {
			if d := at.Sub(run().TopUps[i]); d < 295*time.Second || d > 315*time.Second {
				t.Errorf("renewed after %s", d)
			}
		}
		s.agents.Finish(run().ID, "ok")
		s.becomes("bob", sc.ID, "done")
		asked := s.agents.Asked("/credential")
		s.pass(20*time.Minute, time.Minute)
		if s.agents.Asked("/credential") != asked {
			t.Error("renewed after its end")
		}
	})
	t.Run("a run without one", func(t *testing.T) {
		s, _, run := start(t, func(k *scheduletest.HostKnobs) { k.Bare = true })
		s.until("the question", func() bool { return s.agents.Asked("/credential") == 1 })
		s.pass(20*time.Minute, 5*time.Second)
		if n := s.agents.Asked("/credential"); n != 1 {
			t.Errorf("asked %d times", n)
		}
		// whether it may go on is asked all the same
		s.must(204, "DELETE", "/api/v1/workspaces/us-ops/members/bob", "alice", nil)
		s.pass(6*time.Minute, 5*time.Second)
		s.until("its end", func() bool { return run().Status == "CANCELED" })
	})
	for _, c := range []struct {
		name   string
		status int
		code   string
		again  bool
	}{
		{"unavailable", 503, "UNAVAILABLE", true},
		{"refused", 403, "DELEGATION_REFUSED", true},
		{"not one that is renewed", 409, "CONFLICT", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, sc, run := start(t, func(k *scheduletest.HostKnobs) {
				k.TopUp = func(scheduletest.Run) (int, string) {
					return c.status, `{"error":{"code":"` + c.code + `","message":"x"}}`
				}
			})
			s.pass(2*time.Minute, 5*time.Second)
			n := s.agents.Asked("/credential")
			if c.again && (n < 4 || n > 8) || !c.again && n != 1 {
				t.Errorf("asked %d times in two minutes", n)
			}
			if run().Status != "RUNNING" || s.state("bob") != workspace.GrantActive || s.get("bob", sc.ID).Status != workspace.ScheduleActive {
				t.Errorf("the run is %s, the grant %s", run().Status, s.state("bob"))
			}
			s.agents.Set(func(k *scheduletest.HostKnobs) { k.TopUp = nil })
			s.pass(30*time.Second, 5*time.Second)
			if got := len(run().TopUps) > 0; got != c.again {
				t.Errorf("renewed afterwards: %v", got)
			}
			s.agents.Finish(run().ID, "ok")
			s.becomes("bob", sc.ID, "done")
		})
	}
	t.Run("nobody could, and it failed of it", func(t *testing.T) {
		s, sc, run := start(t, func(k *scheduletest.HostKnobs) {})
		s.until("the first", func() bool { return len(run().TopUps) == 1 })
		s.idp.Set(func(k *scheduletest.Knobs) { k.Down = true })
		s.pass(11*time.Minute, 5*time.Second)
		if s.state("bob") != workspace.GrantActive || run().Status != "RUNNING" {
			t.Fatalf("an identity provider that does not answer ended something: %s %s", s.state("bob"), run().Status)
		}
		s.agents.Fail(run().ID, "TOOL_ERROR")
		s.pass(20*time.Second, 5*time.Second)
		s.becomes("bob", sc.ID, "failed/unavailable")
		if got := s.get("bob", sc.ID); got.Failures != 0 {
			t.Errorf("%d failures counted", got.Failures)
		}
	})
}

// A run whose member may not have it any more gets no new credential and is cancelled.
func TestARunThatMayNotGoOn(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(s *schedules)
		firing string
	}{
		{"they left the workspace", func(s *schedules) {
			s.must(204, "DELETE", "/api/v1/workspaces/us-ops/members/bob", "alice", nil)
		}, "failed/not_member"},
		{"an administrator holds them", func(s *schedules) {
			if _, err := s.store.HoldSchedules(context.Background(), s.tenantA, "bob", true, "alice"); err != nil {
				s.t.Fatal(err)
			}
		}, "failed/held"},
		{"the consent is withdrawn", func(s *schedules) { s.idp.Withdraw("bob") }, "failed/grant_refused"},
		{"they stop the consent here", func(s *schedules) {
			if _, err := s.g.Stop(context.Background(), s.member("bob")); err != nil {
				s.t.Fatal(err)
			}
		}, "failed/no_grant"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			s.consent("bob", "s1")
			sc := s.make("bob", "晨报", "12:00")
			s.pass(time.Hour, time.Hour)
			s.becomes("bob", sc.ID, "running")
			run := s.agents.Runs()[0]
			s.until("the first renewal", func() bool { return len(s.agents.Runs()[0].TopUps) == 1 })
			s.until("a stream", func() bool { return s.agents.Streaming() == 1 })
			c.change(s)
			s.pass(6*time.Minute, 5*time.Second)
			s.becomes("bob", sc.ID, c.firing)
			if got := s.agents.Runs()[0]; got.Status != "CANCELED" || len(got.TopUps) != 1 {
				t.Errorf("the run: %s, renewed %d times", got.Status, len(got.TopUps))
			}
			if s.agents.Asked("POST /v1/runs/"+run.ID+"/cancel") != 1 {
				t.Errorf("%v", s.agents.Requests)
			}
			if got := s.get("bob", sc.ID); got.Failures != 0 {
				t.Errorf("%d failures counted", got.Failures)
			}
		})
	}
}

// T7: three runs in a row that fail pause the schedule; one that succeeds in between starts the count again.
func TestThreeFailuresPauseASchedule(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	day := func(i int, how func(id string), want string) {
		s.t.Helper()
		if i == 0 {
			s.clock.Add(time.Hour)
		} else {
			s.clock.Add(24 * time.Hour)
		}
		s.w.Once(s.ctx)
		s.until("a run", func() bool { return len(s.agents.Runs()) == i+1 })
		how(s.agents.Runs()[i].ID)
		s.until(want, func() bool { return strings.HasPrefix(s.firings("bob", sc.ID)+" ", want+" ") })
	}
	fail := func(id string) { s.agents.Fail(id, "MODEL_ERROR") }
	day(0, fail, "failed/run_failed")
	day(1, fail, "failed/run_failed")
	day(2, func(id string) { s.agents.Finish(id, "ok") }, "done")
	if got := s.get("bob", sc.ID); got.Failures != 0 {
		t.Errorf("a success leaves %d", got.Failures)
	}
	day(3, fail, "failed/run_failed")
	day(4, func(id string) { s.agents.Cancel(id) }, "done/cancelled")
	day(5, fail, "failed/run_failed")
	if got := s.get("bob", sc.ID); got.Status != workspace.ScheduleActive || got.Failures != 2 {
		t.Errorf("after two: %s %d", got.Status, got.Failures)
	}
	day(6, fail, "failed/run_failed")
	got := s.get("bob", sc.ID)
	if got.Status != workspace.SchedulePaused || got.PausedCode != workspace.PausedFailures || got.NextDue != nil {
		t.Errorf("after three: %s %s", got.Status, got.PausedCode)
	}
	s.clock.Add(24 * time.Hour)
	s.w.Once(s.ctx)
	time.Sleep(20 * time.Millisecond)
	if len(s.agents.Runs()) != 7 {
		t.Error("a paused schedule ran")
	}
	it, ok := s.items("bob")["晨报 · 1月6日 12:00 — paused"]
	if !ok || it.Summary != workspace.ScheduleSentence(workspace.PausedFailures) {
		t.Errorf("the inbox:\n%s", s.titles("bob"))
	}
	// resumed by the member it starts from nothing
	if _, err := s.store.ChangeSchedule(context.Background(), s.tenantA, s.ws, "bob", sc.ID, postgres.ScheduleChange{Status: workspace.ScheduleActive}, postgres.DefaultScheduleLimits, 0); err != nil {
		t.Fatal(err)
	}
	day(7, fail, "failed/run_failed")
	if got := s.get("bob", sc.ID); got.Failures != 1 || got.Status != workspace.ScheduleActive {
		t.Errorf("after it was resumed: %d %s", got.Failures, got.Status)
	}
}

// T16: 31 days on the clock: a run a day, the grant kept alive and rotated, and on the last day it can still start.
func TestAMonth(t *testing.T) {
	s := newSchedules(t)
	s.idp.Set(func(k *scheduletest.Knobs) { k.Rotate = true })
	s.agents.Set(func(k *scheduletest.HostKnobs) { k.Autorun = true })
	s.consent("bob", "s1")
	s.consent("carol", "s2")
	daily := s.make("bob", "daily", "12:00")
	monthly, _, err := s.store.CreateSchedule(context.Background(), s.tenantA, postgres.NewSchedule{WorkspaceID: s.ws, Subject: "carol", App: "orders", Action: "order.review", Request: strings.Repeat("0", 64), Name: "monthly",
		Input: json.RawMessage(say), Rule: workspace.ScheduleRule{MonthDay: workspace.LastDay, At: []string{"12:00"}, TZ: "Asia/Shanghai"}}, postgres.DefaultScheduleLimits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.ChangeSchedule(context.Background(), s.tenantA, s.ws, "carol", monthly.ID, postgres.ScheduleChange{Status: workspace.SchedulePaused}, postgres.DefaultScheduleLimits, 0); err != nil {
		t.Fatal(err)
	}
	s.pass(time.Hour, time.Hour)
	s.becomes("bob", daily.ID, "done")
	if _, err := s.store.ChangeSchedule(context.Background(), s.tenantA, s.ws, "carol", monthly.ID, postgres.ScheduleChange{Status: workspace.ScheduleActive}, postgres.DefaultScheduleLimits, 0); err != nil {
		t.Fatal(err)
	}
	refreshes := 0
	for day := 1; day <= 31; day++ {
		s.clock.Add(24 * time.Hour)
		s.w.Upkeep(s.ctx)
		s.w.Once(s.ctx)
		s.until("the day's run", func() bool {
			return strings.HasPrefix(s.firings("bob", daily.ID), "done") && s.get("bob", daily.ID).Last.DueAt.Equal(s.clock.Now())
		})
		if day == 30 {
			refreshes, _, _ = s.idp.Counts()
		}
	}
	s.becomes("carol", monthly.ID, "done")
	if after, _, _ := s.idp.Counts(); refreshes == 0 || after <= refreshes {
		t.Errorf("refreshes: %d, then %d", refreshes, after)
	}
	if s.state("carol") != workspace.GrantActive || s.state("bob") != workspace.GrantActive {
		t.Errorf("the grants: %s %s", s.state("bob"), s.state("carol"))
	}
	// what ended more than 30 days ago is gone
	if n := len(strings.Fields(s.firings("bob", daily.ID))); n < 30 || n > 31 {
		t.Errorf("%d firings are kept", n)
	}
	if n := len(s.agents.Runs()); n != 33 {
		t.Errorf("%d runs", n)
	}
	// the results that were never read are all there
	if n := strings.Count(s.titles("bob"), "— finished"); n != 32 {
		t.Errorf("%d results in the inbox", n)
	}
}
