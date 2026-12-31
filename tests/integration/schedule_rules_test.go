package integration

// D130, D131: the bounds, what a member and an administrator can do with a schedule, and what the inbox says of it.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/schedule"
	"idp-workspace/internal/schedule/scheduletest"
	"idp-workspace/internal/workspace"
)

func (s *schedules) change(who, id string, ch postgres.ScheduleChange, limits postgres.ScheduleLimits) error {
	_, err := s.store.ChangeSchedule(context.Background(), s.tenantA, s.ws, who, id, ch, limits, 0)
	return err
}

func (s *schedules) create(who, name string, limits postgres.ScheduleLimits) (*workspace.Schedule, error) {
	out, _, err := s.store.CreateSchedule(context.Background(), s.tenantA, postgres.NewSchedule{WorkspaceID: s.ws, Subject: who, App: "orders", Action: "order.review", Request: strings.Repeat("0", 64), Name: name,
		Input: json.RawMessage(say), Rule: daily("12:00")}, limits)
	return out, err
}

func (s *schedules) run(who, id string, limits postgres.ScheduleLimits) error {
	_, _, err := s.store.RunSchedule(context.Background(), s.tenantA, s.ws, who, id, "", strings.Repeat("0", 64), limits)
	return err
}

func storeCode(err error) string {
	c, _, _ := strings.Cut(fmt.Sprint(err), ":")
	return c
}

// T7: how many schedules may be active, at the edge, and for two who create at the same moment.
func TestHowManySchedulesAMemberMayHave(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	limits := postgres.DefaultScheduleLimits
	limits.PerMember = 3
	var ids []string
	for i := range 3 {
		sc, err := s.create("bob", fmt.Sprint("n", i), limits)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, sc.ID)
	}
	if _, err := s.create("bob", "one more", limits); storeCode(err) != "SCHEDULE_LIMIT" {
		t.Errorf("the fourth: %v", err)
	}
	if _, err := s.create("carol", "hers", limits); err != nil {
		t.Errorf("another member: %v", err)
	}
	if err := s.change("bob", ids[0], postgres.ScheduleChange{Status: workspace.SchedulePaused}, limits); err != nil {
		t.Fatal(err)
	}
	// one place, eight who want it
	var all sync.WaitGroup
	var mu sync.Mutex
	made := 0
	for i := range 8 {
		all.Go(func() {
			if _, err := s.create("bob", fmt.Sprint("m", i), limits); err == nil {
				mu.Lock()
				made++
				mu.Unlock()
			}
		})
	}
	all.Wait()
	if made != 1 {
		t.Errorf("%d were made for one place", made)
	}
	if err := s.change("bob", ids[0], postgres.ScheduleChange{Status: workspace.ScheduleActive}, limits); storeCode(err) != "SCHEDULE_LIMIT" {
		t.Errorf("resumed over the bound: %v", err)
	}
	// those that wait for a consent count: a consent makes them active all at once
	for i := range 3 {
		if sc, err := s.create("dan", fmt.Sprint("d", i), limits); err != nil || sc.PausedCode != workspace.PausedNoGrant || sc.NextDue != nil {
			t.Fatalf("%+v %v", sc, err)
		}
	}
	if _, err := s.create("dan", "one more", limits); storeCode(err) != "SCHEDULE_LIMIT" {
		t.Errorf("the fourth that waits: %v", err)
	}
	s.consent("dan", "s3")
	if got := s.asOwner(`SELECT count(*)::int FROM schedules WHERE subject = 'dan' AND status = 'active' AND next_due IS NOT NULL`); got != "3" {
		t.Errorf("%s are active after the consent", got)
	}
}

// What a member keeps has an end too, however many of them may be active.
func TestHowManySchedulesAMemberMayKeep(t *testing.T) {
	s := newSchedules(t)
	limits := postgres.DefaultScheduleLimits
	limits.PerMember = 1000
	var last string
	for i := range 100 {
		sc, err := s.create("bob", fmt.Sprint("n", i), limits)
		if err != nil {
			t.Fatalf("number %d: %v", i+1, err)
		}
		last = sc.ID
	}
	if _, err := s.create("bob", "one more", limits); storeCode(err) != "SCHEDULE_LIMIT" {
		t.Errorf("number 101: %v", err)
	}
	if _, err := s.create("carol", "hers", limits); err != nil {
		t.Errorf("another member: %v", err)
	}
	if err := s.store.DeleteSchedule(context.Background(), s.tenantA, s.ws, "bob", last); err != nil {
		t.Fatal(err)
	}
	if _, err := s.create("bob", "one more", limits); err != nil {
		t.Errorf("after one was deleted: %v", err)
	}
}

// T17: the places of the organization, and its runs of a day, are counted for everybody together, however many workers ask at the same moment.
func TestThePlacesOfTheOrganization(t *testing.T) {
	const people = 12
	for _, c := range []struct {
		name    string
		bound   func(l *postgres.ScheduleLimits)
		verdict string
	}{
		{"at the same time", func(l *postgres.ScheduleLimits) { l.ActivePerTenant = 2 }, postgres.NoPlace},
		{"in a day", func(l *postgres.ScheduleLimits) { l.StartsPerTenantDay, l.ActivePerTenant = 2, 100 }, workspace.FiringLimit},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSchedules(t)
			limits := postgres.DefaultScheduleLimits
			c.bound(&limits)
			for i := range people {
				who := fmt.Sprint("m", i)
				s.idp.Put(scheduletest.User{Name: who, Sub: "sub-of-" + who, Tenant: s.tenantA, Roles: []string{authorization.RoleMember}})
				s.consent(who, "s-"+who)
				s.make(who, "n", "12:00")
			}
			s.clock.Add(time.Hour)
			if _, _, err := s.store.RegisterFirings(context.Background(), s.tenantA, 100, schedule.Late); err != nil {
				t.Fatal(err)
			}
			mine, err := s.store.ClaimFirings(context.Background(), s.tenantA, 100, time.Minute)
			if err != nil || len(mine) != people {
				t.Fatalf("%d firings, %v", len(mine), err)
			}
			var all sync.WaitGroup
			verdicts := make(chan string, people)
			for _, f := range mine {
				all.Go(func() {
					verdict, err := s.store.ReserveFiring(context.Background(), f, f.Call, limits)
					if err != nil {
						verdict = err.Error()
					}
					verdicts <- verdict
				})
			}
			all.Wait()
			close(verdicts)
			got := map[string]int{}
			for v := range verdicts {
				got[v]++
			}
			if got[postgres.Reserved] != 2 || got[c.verdict] != people-2 {
				t.Errorf("two places: %v", got)
			}
		})
	}
}

// T7, T18: only what was started counts for the day, and deleting a schedule gives nothing back.
func TestHowManyRunsADay(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	s.consent("carol", "s2")
	s.agents.Set(func(k *scheduletest.HostKnobs) { k.Autorun = true })
	s.w.Limits.StartsPerDay, s.w.Limits.StartsPerTenantDay = 3, 5
	started := func(who, name string) (string, string) {
		s.t.Helper()
		sc, err := s.create(who, name, s.w.Limits)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.run(who, sc.ID, s.w.Limits); err != nil {
			return sc.ID, storeCode(err)
		}
		s.w.Once(s.ctx)
		s.until("its end", func() bool { f := s.firings(who, sc.ID); return f == "done" || strings.HasPrefix(f, "skipped") })
		return sc.ID, s.firings(who, sc.ID)
	}
	for i := range 3 {
		id, got := started("bob", fmt.Sprint("n", i))
		if got != "done" {
			t.Fatalf("run %d: %s", i, got)
		}
		if err := s.store.DeleteSchedule(context.Background(), s.tenantA, s.ws, "bob", id); err != nil {
			t.Fatal(err)
		}
	}
	id, got := started("bob", "again")
	if got != "SCHEDULE_LIMIT" {
		t.Errorf("the fourth of a day, after the others were deleted: %s", got)
	}
	s.clock.Add(time.Hour) // and by its time
	s.w.Once(s.ctx)
	s.becomes("bob", id, "skipped/limit")
	if it, ok := s.items("bob")["again · 12月31日 12:00 — not run"]; !ok || it.Summary != workspace.ScheduleSentence("limit") {
		t.Errorf("the inbox: %s", s.titles("bob"))
	}
	// the organization's: two are left
	for i := range 2 {
		if _, got := started("carol", fmt.Sprint("c", i)); got != "done" {
			t.Errorf("carol's run %d: %s", i, got)
		}
	}
	if _, got := started("carol", "third"); got != "skipped/limit" {
		t.Errorf("the organization's sixth: %s", got)
	}
	// a day later there is room again; what was skipped has not counted
	s.clock.Add(23*time.Hour + 30*time.Minute)
	s.w.Once(s.ctx)
	if err := s.run("bob", id, s.w.Limits); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

// T18: by hand, by the one who made it, once at a time, and not for who is held or has no grant.
func TestAScheduleIsRunByHand(t *testing.T) {
	s := newSchedules(t)
	s.agents.Set(func(k *scheduletest.HostKnobs) { k.Deadline = 4 * time.Hour }) // the clock jumps by an hour while a run goes on
	limits := postgres.DefaultScheduleLimits
	waits := s.make("bob", "晨报", "12:00")
	if err := s.run("bob", waits.ID, limits); storeCode(err) != "SCHEDULE_NO_GRANT" {
		t.Errorf("without a grant: %v", err)
	}
	s.consent("bob", "s1")
	if err := s.run("carol", waits.ID, limits); storeCode(err) != "NOT_FOUND" {
		t.Errorf("somebody else's: %v", err)
	}
	next := *s.get("bob", waits.ID).NextDue
	idem, request := strings.Repeat("a", 64), strings.Repeat("b", 64)
	first, replayed, err := s.store.RunSchedule(context.Background(), s.tenantA, s.ws, "bob", waits.ID, idem, request, limits)
	if err != nil || replayed || first.Origin != workspace.FiringByHand || first.Status != workspace.FiringDue {
		t.Fatalf("%+v %v %v", first, replayed, err)
	}
	if again, replayed, err := s.store.RunSchedule(context.Background(), s.tenantA, s.ws, "bob", waits.ID, idem, request, limits); err != nil || !replayed || again.ID != first.ID {
		t.Errorf("the same key: %+v %v %v", again, replayed, err)
	}
	if _, _, err := s.store.RunSchedule(context.Background(), s.tenantA, s.ws, "bob", waits.ID, idem, idem, limits); storeCode(err) != "CONFLICT" {
		t.Errorf("the key for another request: %v", err)
	}
	s.clock.Add(time.Second)
	if err := s.run("bob", waits.ID, limits); storeCode(err) != "SCHEDULE_RUNNING" {
		t.Errorf("a second while the first is due: %v", err)
	}
	s.w.Once(s.ctx)
	s.becomes("bob", waits.ID, "running")
	if got := s.get("bob", waits.ID); !got.NextDue.Equal(next) {
		t.Errorf("a run by hand moved the next time to %v", got.NextDue)
	}
	// its time comes while it runs
	s.clock.Add(time.Hour)
	s.w.Once(s.ctx)
	s.becomes("bob", waits.ID, "skipped/still_running running")
	s.agents.Finish(s.agents.Runs()[0].ID, "ok")
	s.becomes("bob", waits.ID, "skipped/still_running done")

	// held: nothing is made, resumed or run, and nothing says it was due
	if _, err := s.store.HoldSchedules(context.Background(), s.tenantA, "bob", true, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.create("bob", "new", limits); storeCode(err) != "SCHEDULES_HELD" {
		t.Errorf("made while held: %v", err)
	}
	if err := s.run("bob", waits.ID, limits); storeCode(err) != "SCHEDULES_HELD" {
		t.Errorf("run while held: %v", err)
	}
	if err := s.change("bob", waits.ID, postgres.ScheduleChange{Status: workspace.SchedulePaused}, limits); err != nil {
		t.Errorf("paused while held: %v", err)
	}
	if err := s.change("bob", waits.ID, postgres.ScheduleChange{Status: workspace.ScheduleActive}, limits); storeCode(err) != "SCHEDULES_HELD" {
		t.Errorf("resumed while held: %v", err)
	}
	unsaid := s.make("carol", "without a consent", "12:00") // it waits for one, which does not make it hers to resume
	if _, err := s.store.HoldSchedules(context.Background(), s.tenantA, "carol", true, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.change("carol", unsaid.ID, postgres.ScheduleChange{Status: workspace.ScheduleActive}, limits); storeCode(err) != "SCHEDULES_HELD" {
		t.Errorf("one that waits for a consent, resumed while held: %v", err)
	}
	if err := s.store.DeleteSchedule(context.Background(), s.tenantA, s.ws, "bob", waits.ID); err != nil {
		t.Errorf("deleted while held: %v", err)
	}
	if _, err := s.create("bob", "made again", limits); storeCode(err) != "SCHEDULES_HELD" {
		t.Errorf("deleted and made again: %v", err)
	}
	if _, err := s.store.HoldSchedules(context.Background(), s.tenantA, "bob", false, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.create("bob", "made again", limits); err != nil {
		t.Errorf("after the hold: %v", err)
	}
}

// A run by hand at the very moment at which the schedule is due: there is one firing of a moment, and the time after it is counted all the same.
func TestAMomentHasOneFiring(t *testing.T) {
	s := newSchedules(t)
	ctx, limits := context.Background(), postgres.DefaultScheduleLimits
	s.consent("bob", "s1")
	s.consent("carol", "s2")
	hand, timed := s.make("bob", "by hand first", "12:00"), s.make("carol", "by time first", "12:00")
	s.clock.Add(time.Hour)
	if err := s.run("bob", hand.ID, limits); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.store.RegisterFirings(ctx, s.tenantA, 10, schedule.Late); err != nil {
		t.Fatalf("the times of a tenant are not registered any more: %v", err)
	}
	if got := s.get("bob", hand.ID); s.firings("bob", hand.ID) != "due" || !got.NextDue.Equal(time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("%s, and the next at %v", s.firings("bob", hand.ID), got.NextDue)
	}
	s.owner(`UPDATE schedule_firings SET status = 'done', started_at = due_at, ended_at = due_at WHERE subject = 'carol'`)
	if err := s.run("carol", timed.ID, limits); storeCode(err) != "SCHEDULE_RUNNING" {
		t.Errorf("a second of the same moment: %v", err)
	}
	s.clock.Add(time.Microsecond)
	if err := s.run("carol", timed.ID, limits); err != nil {
		t.Errorf("a moment later: %v", err)
	}
}

// T16: the member is told once, a week before their consent ends, and once more in the same item when it has ended.
func TestAMemberIsToldBeforeTheirConsentEnds(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	s.consent("carol", "s2") // she has no schedule that would stop
	sc := s.make("bob", "晨报", "12:00")
	forward := func(d time.Duration) {
		for ; d > 0; d -= 12 * time.Hour {
			s.clock.Add(min(d, 12*time.Hour))
			s.maintain()
		}
	}
	forward(83*24*time.Hour - time.Minute)
	if got := s.titles("bob"); got != "" {
		t.Fatalf("told too early: %s", got)
	}
	forward(time.Minute)
	const soon, over = "The consent for scheduled tasks ends soon", "Scheduled tasks are paused"
	told, ok := s.items("bob")[soon]
	if !ok || !strings.Contains(told.Summary, "2027-03-31") || told.Status != "open" {
		t.Fatalf("a week before: %q %+v", s.titles("bob"), told)
	}
	forward(6 * 24 * time.Hour)
	if got := s.items("bob"); len(got) != 1 || got[soon].Version != told.Version || !got[soon].UpdatedAt.Equal(told.UpdatedAt) {
		t.Errorf("told again: %+v", got)
	}
	forward(24 * time.Hour)
	if got := s.items("bob"); len(got) != 1 || got[over].ID != told.ID || got[over].Summary != workspace.ScheduleSentence(workspace.PausedGrantExpired) {
		t.Errorf("at its end: %+v", got)
	}
	if got := s.get("bob", sc.ID); got.Status != workspace.SchedulePaused || got.PausedCode != workspace.PausedGrantExpired {
		t.Errorf("the schedule: %s %s", got.Status, got.PausedCode)
	}
	if got := s.titles("carol"); got != "" {
		t.Errorf("somebody without a schedule: %s", got)
	}
	s.consent("bob", "s3")
	if got := s.get("bob", sc.ID); got.Status != workspace.ScheduleActive || s.items("bob")[over].Status == "open" {
		t.Errorf("after another consent: %s, the item %s", got.Status, s.items("bob")[over].Status)
	}
}

// T18: a change of the times counts from now, and one of the name moves nothing.
func TestTheTimesOfAScheduleAreChanged(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	limits := postgres.DefaultScheduleLimits
	sc := s.make("bob", "晨报", "12:00")
	name := "晚报"
	s.clock.Add(61 * time.Minute) // it is due, and nobody has registered it yet
	if err := s.change("bob", sc.ID, postgres.ScheduleChange{Name: &name}, limits); err != nil {
		t.Fatal(err)
	}
	if got := s.get("bob", sc.ID); got.Name != name || !got.NextDue.Equal(*sc.NextDue) {
		t.Errorf("a new name lost the time that was due: %+v", got)
	}
	rule := daily("11:00")
	if err := s.change("bob", sc.ID, postgres.ScheduleChange{Rule: &rule}, limits); err != nil {
		t.Fatal(err)
	}
	if got := s.get("bob", sc.ID); !got.NextDue.Equal(time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("after the change: %v", got.NextDue)
	}
	s.w.Once(s.ctx)
	if got := s.firings("bob", sc.ID); got != "" {
		t.Errorf("a time that has gone ran: %s", got)
	}
	// paused and resumed days later: nothing is made up for
	if err := s.change("bob", sc.ID, postgres.ScheduleChange{Status: workspace.SchedulePaused}, limits); err != nil {
		t.Fatal(err)
	}
	s.clock.Add(100 * time.Hour)
	s.w.Once(s.ctx)
	if err := s.change("bob", sc.ID, postgres.ScheduleChange{Status: workspace.ScheduleActive}, limits); err != nil {
		t.Fatal(err)
	}
	s.w.Once(s.ctx)
	if got := s.firings("bob", sc.ID); got != "" || !s.get("bob", sc.ID).NextDue.After(s.clock.Now()) {
		t.Errorf("after the pause: %q %v", got, s.get("bob", sc.ID).NextDue)
	}
	if _, err := s.store.ChangeSchedule(context.Background(), s.tenantA, s.ws, "bob", sc.ID, postgres.ScheduleChange{Name: &name}, limits, 1); storeCode(err) != "CONFLICT" {
		t.Errorf("a change of an old version: %v", err)
	}
}

// 4.4: one item for one streak of failures; a success closes it, and the next streak has its own.
func TestTheInboxOfFailures(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	refuse := func(on bool) {
		s.agents.Set(func(k *scheduletest.HostKnobs) {
			k.Autorun, k.Create = true, nil
			if on {
				k.Create = func(int) (int, string) { return 422, `{"error":{"code":"INVALID","message":"x"}}` }
			}
		})
	}
	open := func() (titles []string) {
		s.t.Helper()
		for title, it := range s.items("bob") {
			if it.Status == "open" && it.Kind == workspace.ItemNotification {
				titles = append(titles, title)
			}
		}
		return titles
	}
	day := func(want string) {
		s.t.Helper()
		s.until(want, func() bool { return strings.HasPrefix(s.firings("bob", sc.ID)+" ", want+" ") })
	}
	refuse(true)
	s.clock.Add(time.Hour)
	s.w.Once(s.ctx)
	day("failed/refused")
	first := open()
	s.clock.Add(24 * time.Hour)
	s.w.Once(s.ctx)
	day("failed/refused failed/refused")
	if second := open(); len(first) != 1 || first[0] != "晨报 · 12月31日 12:00 — not run" || len(second) != 1 || second[0] != "晨报 · 1月1日 12:00 — not run" {
		t.Errorf("a streak: %q, then %q", first, second)
	}
	if n := s.asOwner(`SELECT count(*)::int FROM inbox_items WHERE kind = 'notification'`); n != "1" {
		t.Errorf("%s items for one streak", n)
	}
	refuse(false)
	s.clock.Add(24 * time.Hour)
	s.w.Once(s.ctx)
	day("done")
	if got := open(); len(got) != 0 {
		t.Errorf("after a success: %q", got)
	}
	refuse(true)
	s.clock.Add(24 * time.Hour)
	s.w.Once(s.ctx)
	day("failed/refused")
	if got := open(); len(got) != 1 || got[0] != "晨报 · 1月3日 12:00 — not run" {
		t.Errorf("the next streak: %q", got)
	}
	if n := s.asOwner(`SELECT count(*)::int FROM inbox_items WHERE kind = 'notification'`); n != "2" {
		t.Errorf("%s items for two streaks", n)
	}
	if s.get("bob", sc.ID).Status != workspace.ScheduleActive {
		t.Error("what the platform refused has paused the schedule")
	}
}

// 4.4: a new result closes the older ones the member has read, and only those.
func TestOlderResultsGoWhenTheyWereRead(t *testing.T) {
	s := newSchedules(t)
	s.consent("bob", "s1")
	sc := s.make("bob", "晨报", "12:00")
	other := s.make("bob", "周报", "12:00")
	read := func(title string) {
		s.t.Helper()
		it, ok := s.items("bob")[title]
		if !ok {
			t.Fatalf("no %q in\n%s", title, s.titles("bob"))
		}
		s.must(200, "POST", "/v1/workspaces/us-ops/inbox/"+it.ID+"/marks", "bob", map[string]any{"read": true})
	}
	day := func(n int) (mine string) {
		s.t.Helper()
		if n == 0 {
			s.clock.Add(time.Hour)
		} else {
			s.clock.Add(24 * time.Hour)
		}
		s.w.Once(s.ctx)
		s.becomesFirst("bob", sc.ID, "running")
		s.becomesFirst("bob", other.ID, "running")
		return s.get("bob", sc.ID).Last.RunID
	}
	finish := func() {
		s.t.Helper()
		for _, r := range s.agents.Runs() {
			s.agents.Finish(r.ID, "ok")
		}
		s.becomesFirst("bob", sc.ID, "done")
		s.becomesFirst("bob", other.ID, "done")
	}
	status := func(title string) string { return s.items("bob")[title].Status }

	day(0)
	finish()
	read("晨报 · 12月31日 12:00 — finished")
	read("周报 · 12月31日 12:00 — finished")
	day(1)
	if got := status("晨报 · 12月31日 12:00 — finished"); got != "open" {
		t.Errorf("closed before the new result was there: %s", got)
	}
	s.until("its item", func() bool { _, ok := s.items("bob")["晨报 · 1月1日 12:00 — running"]; return ok })
	read("晨报 · 1月1日 12:00 — running") // opened while it ran, not looked at afterwards
	finish()
	s.until("closed", func() bool { return status("晨报 · 12月31日 12:00 — finished") == "resolved" })
	day(2)
	finish()
	if got := status("晨报 · 1月1日 12:00 — finished"); got != "open" {
		t.Errorf("a result nobody has read is %s", got)
	}
	if got := status("周报 · 12月31日 12:00 — finished"); got != "resolved" {
		t.Errorf("the other schedule's: %s", got)
	}
	if got := status("晨报 · 1月2日 12:00 — finished"); got != "open" {
		t.Errorf("the newest: %s", got)
	}
}

func (s *schedules) becomesFirst(who, id, want string) {
	s.t.Helper()
	s.until(want, func() bool { return strings.HasPrefix(s.firings(who, id)+" ", want+" ") })
}
