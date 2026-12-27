package runs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/runs/runstest"
	"idp-workspace/internal/workspace"
)

// inboxTable is the store as the recovery sees it: one item per run, which asks Allow as PutItem does.
type inboxTable struct {
	mu     sync.Mutex
	items  map[string]*workspace.InboxItem
	order  []string
	writes []string // "run_1 — finished"
	before func()   // runs at the start of the next PutItem
	marks  []string
	ended  []string
}

func newTable() *inboxTable { return &inboxTable{items: map[string]*workspace.InboxItem{}} }

func (s *inboxTable) PutItem(_ context.Context, _, _, _ string, in postgres.ItemInput) (*workspace.InboxItem, bool, error) {
	s.mu.Lock()
	hook := s.before
	s.before = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run := strings.TrimPrefix(in.ExternalRef, "run:")
	it := s.items[run]
	if it == nil {
		it = &workspace.InboxItem{ExternalRef: in.ExternalRef}
		s.items[run] = it
		s.order = append(s.order, run)
	} else if in.Allow != nil && !in.Allow(it) {
		return it, false, nil
	}
	it.Title, it.Summary, it.DueAt, it.Sources, it.Version = in.Title, in.Summary, in.DueAt, in.Sources, it.Version+1
	_, state := splitTitle(in.Title)
	s.writes = append(s.writes, run+state)
	return it, false, nil
}

func (s *inboxTable) StuckRuns(_ context.Context, _, _, _ string, q postgres.StuckRunQuery) (out []postgres.StuckRun, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.order) - 1; i >= 0 && len(out) < q.Limit; i-- {
		it := s.items[s.order[i]]
		match := false
		for _, x := range q.Suffixes {
			match = match || strings.HasSuffix(it.Title, x)
		}
		for _, x := range q.Skip {
			match = match && x != s.order[i]
		}
		if match && it.Summary != q.Settled {
			out = append(out, postgres.StuckRun{RunID: s.order[i], Thread: "thr_1", Title: it.Title, DueAt: it.DueAt, Version: it.Version})
		}
	}
	return out, nil
}

func (s *inboxTable) MarkRunFiles(_ context.Context, _, run string, withheld []string, unopenable []int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marks = append(s.marks, fmt.Sprint(run, withheld, unopenable))
	return true, nil
}

func (s *inboxTable) EndRun(_ context.Context, _, run string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = append(s.ended, run)
	return nil
}

func (s *inboxTable) get(run string) workspace.InboxItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.items[run]
}

func (s *inboxTable) written() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.writes, "\n")
}

var bob = Member{Tenant: "t1", Workspace: "w1", Subject: "bob"}

func runOf(id string) Run {
	return Run{Tenant: "t1", Workspace: "w1", Subject: "bob", Token: "tok", RunID: id, Title: "Ask"}
}

// stuck puts an item of the run in a state, as a follower that is no longer there left it.
func (s *inboxTable) stuck(t *testing.T, run, state, summary string, due *time.Time) {
	t.Helper()
	in := (&Follower{}).item(runOf(run), state, summary)
	in.DueAt = due
	if _, _, err := s.PutItem(t.Context(), "", "", "", in); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.writes = nil
	s.mu.Unlock()
}

// recovery is a follower with short limits, and round, which runs one round and waits for its end.
func recovery(s *inboxTable, h *runstest.Host) (f *Follower, round func()) {
	f = &Follower{Store: s, Files: s, Tickets: s, Stuck: s, Endpoint: h.URL,
		Recovery: Recovery{Every: time.Nanosecond, StatusWait: 300 * time.Millisecond, ReplayWait: 600 * time.Millisecond, Retry: time.Hour}}
	return f, func() {
		f.RecoverRuns(bob, func() (string, error) { return "tok", nil })
		for f.rounds.busy() > 0 {
			time.Sleep(time.Millisecond)
		}
	}
}

func (r *rounds) busy() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.active)
}

const (
	evStarted  = `{"type":"RUN_STARTED"}`
	evDone     = `{"type":"RUN_FINISHED","outcome":{"type":"success"}}`
	evDecided  = `{"type":"CUSTOM","name":"idp.host/confirmation.decided","value":{}}`
	evWithheld = `{"type":"CUSTOM","name":"idp.host/attachment.withheld","value":{"ref":"0c9d4e7a-51b2-4f6e-8a3d-2e6b9c1f7d05"}}`
)

func evAsks(tool, until string) string {
	return `{"type":"RUN_FINISHED","outcome":{"type":"interrupt","interrupts":[{"type":"confirmation","tool":"` + tool + `","expiresAt":"` + until + `"}]}}`
}

func longAgo() time.Time { return time.Now().Add(-time.Hour) }

func finished(text string) runstest.Run {
	return runstest.Run{Status: "COMPLETED", FinishedAt: longAgo(), Events: join([]string{evStarted}, says(text), []string{evDone})}
}

// R4: the state of a run's item only moves up; what says the same is not written.
func TestARunsItemOnlyMovesForward(t *testing.T) {
	due := time.Date(2026, 12, 22, 10, 0, 0, 123456789, time.UTC)
	later := due.Add(time.Hour)
	it := func(state, summary string, at *time.Time) postgres.ItemInput {
		in := (&Follower{}).item(runOf("run_1"), state, summary)
		in.DueAt = at
		return in
	}
	for _, c := range []struct {
		name     string
		old, new postgres.ItemInput
		want     bool
	}{
		{"finished, then could not follow", it(stateFinished, "a", nil), it(stateUnavailable, "b", nil), false},
		{"finished, then running", it(stateFinished, "a", nil), it(stateRunning, "b", nil), false},
		{"finished, then awaiting", it(stateFinished, "a", nil), it(stateAwaiting, "b", nil), false},
		{"finished, then finished otherwise", it(stateFinished, "a", nil), it(stateFinished, "b", nil), false},
		{"failed, then finished", it(stateFailed, "a", nil), it(stateFinished, "b", nil), false},
		{"could not follow, then finished", it(stateUnavailable, "a", nil), it(stateFinished, "b", nil), true},
		{"could not follow, then failed", it(stateUnavailable, "a", nil), it(stateFailed, "b", nil), true},
		{"could not follow, then running", it(stateUnavailable, "a", nil), it(stateRunning, "b", nil), false},
		{"could not follow, then gone", it(stateUnavailable, "a", nil), it(stateUnavailable, goneSummary, nil), true},
		{"gone, then could not follow", it(stateUnavailable, goneSummary, nil), it(stateUnavailable, "a", nil), false},
		{"gone, then finished", it(stateUnavailable, goneSummary, nil), it(stateFinished, "a", nil), true},
		{"running, then awaiting", it(stateRunning, "a", nil), it(stateAwaiting, "b", &due), true},
		{"awaiting, then running", it(stateAwaiting, "a", &due), it(stateRunning, "b", nil), true},
		{"running, then the same", it(stateRunning, "a", nil), it(stateRunning, "a", nil), false},
		{"awaiting, then the same", it(stateAwaiting, "a", &due), it(stateAwaiting, "a", &due), false},
		{"awaiting, then until another time", it(stateAwaiting, "a", &due), it(stateAwaiting, "a", &later), true},
		{"erased, then finished", postgres.ItemInput{Title: "[erased]"}, it(stateFinished, "a", nil), false},
	} {
		stored := &workspace.InboxItem{Title: c.old.Title, Summary: c.old.Summary}
		if c.old.DueAt != nil { // the column keeps microseconds
			kept := c.old.DueAt.Truncate(time.Microsecond)
			stored.DueAt = &kept
		}
		if got := forward(c.new)(stored); got != c.want {
			t.Errorf("%s: written %v, want %v", c.name, got, c.want)
		}
	}
}

// R4: every write of the follower carries the rule, the first and the last too.
func TestEveryWriteOfTheFollowerCarriesTheRule(t *testing.T) {
	h := runstest.New(t)
	h.Set("run_1", runstest.Run{Status: "RUNNING", Events: join([]string{evStarted, evAsks("a__b", "2999-01-01T00:00:00Z"), evDecided, evStarted}, says("ok"), []string{evDone})})
	store := &items{}
	f := &Follower{Store: store, Endpoint: h.URL, MaxWait: time.Second}
	if err := f.Started(t.Context(), runOf("run_1")); err != nil {
		t.Fatal(err)
	}
	f.Follow(runOf("run_1"))
	if n := len(store.all()); n != 4 {
		t.Fatalf("%d writes, want running, awaiting, running, finished", n)
	}
	for _, in := range store.all() {
		if in.Allow == nil || in.Allow(&workspace.InboxItem{Title: "Ask — finished"}) {
			t.Errorf("%q would replace a run's end", in.Title)
		}
	}
}

func TestALostItemGetsTheEndOfItsRun(t *testing.T) {
	h := runstest.New(t)
	h.Set("run_1", runstest.Run{Status: "COMPLETED", FinishedAt: longAgo(), Events: join([]string{evStarted, `{"type":"CUSTOM","name":"idp.host/file.delivered","value":{"name":"a.docx"}}`},
		says("Order 1001 waits."), []string{sourcesEvent(goodSources), evDone})})
	h.Set("run_2", runstest.Run{Status: "FAILED", FinishedAt: longAgo(), Events: []string{evStarted, `{"type":"RUN_ERROR","code":"MODEL_ERROR","message":"m"}`}})
	h.Set("run_3", runstest.Run{Status: "CANCELED", FinishedAt: longAgo(), Events: []string{evStarted, `{"type":"RUN_ERROR","code":"CANCELED","message":"by you"}`}})
	s := newTable()
	s.stuck(t, "run_1", stateRunning, "The agent run run_1 has started.", nil)
	s.stuck(t, "run_2", stateAwaiting, "x", nil)
	s.stuck(t, "run_3", stateUnavailable, "The workspace could not follow run run_3.", nil)
	_, round := recovery(s, h)
	round()
	for run, want := range map[string]string{"run_1": "Ask — finished|Files delivered: a.docx\n\nOrder 1001 waits.", "run_2": "Ask — failed|MODEL_ERROR m", "run_3": "Ask — failed|CANCELED by you"} {
		if it := s.get(run); it.Title+"|"+it.Summary != want {
			t.Errorf("%s: %q %q", run, it.Title, it.Summary)
		}
	}
	if it := s.get("run_1"); len(it.Sources) != 2 {
		t.Errorf("the sources were not kept: %+v", it.Sources)
	}
	if len(s.ended) != 3 {
		t.Errorf("the tickets of %v were ended", s.ended)
	}
	n := len(h.Requests(""))
	round()
	if len(h.Requests("")) != n {
		t.Error("items with an end are looked at again")
	}
}

// R1: a host that does not answer holds a round for the status' limit only; the place is given back.
func TestARoundLetsGoOfAHostThatDoesNotAnswer(t *testing.T) {
	for name, silent := range map[string]string{"the status": "run_1", "the events": "run_1/events"} {
		h := runstest.New(t)
		h.Before = func(_ http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, silent) {
				<-r.Context().Done()
				return true
			}
			return false
		}
		h.Set("run_1", finished("ok"))
		s := newTable()
		s.stuck(t, "run_1", stateRunning, "x", nil)
		f, _ := recovery(s, h)
		start := time.Now()
		f.RecoverRuns(bob, func() (string, error) { return "tok", nil })
		if d := time.Since(start); d > 100*time.Millisecond {
			t.Errorf("%s: the caller waited %v", name, d)
		}
		waitFor(t, name+": the round to end", func() bool { return f.rounds.busy() == 0 })
		if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
			t.Errorf("%s: the round took %v", name, d)
		}
		if s.written() != "" {
			t.Errorf("%s: written %s", name, s.written())
		}
	}
}

// R2: how often rounds start, on a clock of the test's.
func TestRoundsAreLimited(t *testing.T) {
	now := time.Now()
	r := &rounds{nowFunc: func() time.Time { return now }}
	l := Recovery{}.withDefaults()
	m := func(i int) Member { return Member{"t1", "w1", fmt.Sprint("u", i)} }
	if !r.begin(m(0), l) || r.begin(m(0), l) {
		t.Fatal("one round of a member at a time")
	}
	other := Member{"t1", "w2", "u0"}
	if !r.begin(other, l) {
		t.Fatal("another workspace is held up by the first")
	}
	if !r.begin(m(1), l) || !r.begin(m(2), l) || r.begin(m(3), l) {
		t.Fatal("four rounds at the same time, no more")
	}
	r.end(m(0))
	if !r.begin(m(3), l) {
		t.Fatal("a round the common limit refused is counted as the member's")
	}
	r.end(m(3))
	now = now.Add(59 * time.Second)
	if r.begin(m(0), l) {
		t.Fatal("a second round within 60 s")
	}
	now = now.Add(time.Second)
	if !r.begin(m(0), l) {
		t.Fatal("no round after 60 s")
	}
	for _, x := range []Member{m(0), m(1), m(2), other} {
		r.end(x)
	}
	r.later(m(0), "run_1", l.Retry)
	r.later(m(1), "run_2", l.Retry)
	if fmt.Sprint(r.waiting(m(0))) != "[run_1]" || len(r.waiting(other)) != 0 {
		t.Fatalf("left out: %v %v", r.waiting(m(0)), r.waiting(other))
	}
	now = now.Add(l.Retry)
	if len(r.waiting(m(0))) != 0 {
		t.Fatal("a run is left out for longer than it should")
	}
	r.begin(other, l)
	r.end(other)
	if len(r.last) != 1 || len(r.retry) != 0 || len(r.active) != 0 {
		t.Fatalf("what decides nothing is kept: %d %d %d", len(r.last), len(r.retry), len(r.active))
	}
}

// R2: a round asks for at most 20 statuses and reads at most 5 runs; asking again and again starts nothing.
func TestARoundAsksOnlySoMuch(t *testing.T) {
	h := runstest.New(t)
	s := newTable()
	for i := range 25 {
		id := fmt.Sprintf("run_%d", i)
		h.Set(id, finished("ok"))
		s.stuck(t, id, stateRunning, "x", nil)
	}
	f, round := recovery(s, h)
	f.Recovery.Every = time.Hour
	for range 20 {
		round()
	}
	if status, events := len(h.Requests(""))-len(h.Requests("/events")), len(h.Requests("/events")); status != 20 || events != 5 {
		t.Errorf("%d statuses and %d streams were asked for", status, events)
	}
}

// R3: runs that cannot be read do not keep the place of one that can, and trouble of the host's is no run's fault.
func TestWhatCannotBeRepairedDoesNotHoldUpTheRest(t *testing.T) {
	h := runstest.New(t)
	s := newTable()
	h.Set("run_old", finished("ok"))
	s.stuck(t, "run_old", stateRunning, "x", nil)
	for i := range 20 {
		s.stuck(t, fmt.Sprintf("bad_%d", i), stateRunning, "x", nil)
	}
	h.Before = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "bad_") {
			w.WriteHeader(403)
			return true
		}
		return false
	}
	_, round := recovery(s, h)
	round()
	if len(h.Requests("run_old")) != 0 {
		t.Fatal("the newest twenty come first")
	}
	round()
	if s.get("run_old").Title != "Ask — finished" {
		t.Errorf("the next round did not reach the one that can be repaired: %v", h.Requests(""))
	}

	for name, answer := range map[string]int{"502": 502, "401": 401, "429": 429} {
		h, s := runstest.New(t), newTable()
		for _, id := range []string{"run_1", "run_2"} {
			h.Set(id, finished("ok"))
			s.stuck(t, id, stateRunning, "x", nil)
		}
		h.Answer(answer, "")
		_, round := recovery(s, h)
		round()
		if n := len(h.Requests("")); n != 1 {
			t.Errorf("%s: the round went on after it: %d requests", name, n)
		}
		h.Answer(0, "")
		round()
		if s.get("run_1").Title != "Ask — finished" || s.get("run_2").Title != "Ask — finished" {
			t.Errorf("%s: the next round did not repair: %s", name, s.written())
		}
	}
}

// R5: a run that ended a moment ago is its live follower's to report.
func TestARunThatEndedAMomentAgoIsLeftToItsFollower(t *testing.T) {
	for ago, want := range map[time.Duration]string{10 * time.Second: "Ask — running", 40 * time.Second: "Ask — finished"} {
		h, s := runstest.New(t), newTable()
		r := finished("ok")
		r.FinishedAt = time.Now().Add(-ago)
		h.Set("run_1", r)
		s.stuck(t, "run_1", stateRunning, "x", nil)
		_, round := recovery(s, h)
		round()
		if got := s.get("run_1").Title; got != want {
			t.Errorf("ended %v ago: %q", ago, got)
		}
		if want == "Ask — running" && len(h.Requests("/events")) != 0 {
			t.Errorf("ended %v ago: its events were read", ago)
		}
	}
}

// R8: only idp-host's own NOT_FOUND says that a run is gone.
func TestOnlyTheHostsOwnWordSaysThatARunIsGone(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		gone   bool
	}{
		"502":                      {502, "", false},
		"401":                      {401, `{"error":{"code":"UNAUTHENTICATED"}}`, false},
		"403":                      {403, `{"error":{"code":"FORBIDDEN"}}`, false},
		"404 without a body":       {404, "", false},
		"404 of a proxy":           {404, "<h1>not found</h1>", false},
		"404 with another code":    {404, `{"error":{"code":"NO_ROUTE"}}`, false},
		"200 that is not the host": {200, "<h1>sign in</h1>", false},
		"NOT_FOUND, not a 404":     {500, `{"error":{"code":"NOT_FOUND"}}`, false},
		"404 NOT_FOUND":            {404, `{"error":{"code":"NOT_FOUND","message":"run not found"}}`, true},
	} {
		h, s := runstest.New(t), newTable()
		s.stuck(t, "run_1", stateRunning, "x", nil)
		h.Answer(c.status, c.body)
		_, round := recovery(s, h)
		round()
		it := s.get("run_1")
		if gone := it.Title == "Ask — result unavailable" && it.Summary == goneSummary; gone != c.gone || (!c.gone && s.written() != "") {
			t.Errorf("%s: %q %q", name, it.Title, it.Summary)
		}
		if c.gone {
			if len(s.ended) != 0 {
				t.Errorf("%s: tickets", name)
			}
			n := len(h.Requests(""))
			round()
			if len(h.Requests("")) != n {
				t.Errorf("%s: the run is asked for again", name)
			}
		}
	}
}

// R9, R11: a replay that breaks off writes nothing: no item, no marks, no end of the tickets; the run is left out for a while.
func TestAReplayThatBreaksOffWritesNothing(t *testing.T) {
	h, s := runstest.New(t), newTable()
	events := join([]string{evStarted, evWithheld, evAsks("a__b", "2026-01-01T00:00:00Z"), evDecided, evStarted}, says("half"), says("whole"), []string{evDone})
	h.Set("run_1", runstest.Run{Status: "COMPLETED", FinishedAt: longAgo(), Events: events, CutAfter: 8})
	s.stuck(t, "run_1", stateAwaiting, "x", nil)
	f, round := recovery(s, h)
	round()
	if s.written() != "" || len(s.marks) != 0 || len(s.ended) != 0 {
		t.Errorf("written %q, marks %v, tickets %v", s.written(), s.marks, s.ended)
	}
	if fmt.Sprint(f.rounds.waiting(bob)) != "[run_1]" {
		t.Errorf("left out: %v", f.rounds.waiting(bob))
	}
}

// R10, R11: the replay goes on after every interruption, writes nothing on the way, and marks the files once, with all of them.
func TestARunThatWasConfirmedTwiceIsReplayedToItsEnd(t *testing.T) {
	h, s := runstest.New(t), newTable()
	h.Set("run_1", runstest.Run{Status: "COMPLETED", FinishedAt: longAgo(), Events: join(
		[]string{evStarted, evWithheld, `{"type":"CUSTOM","name":"idp.host/file.delivered","value":{"name":"a.docx"}}`}, says("before"), []string{evAsks("a__b", "2026-01-01T00:00:00Z"), evDecided, evStarted,
			`{"type":"CUSTOM","name":"idp.host/attachments.unopenable","value":{"refs":["attachment:2"]}}`, evAsks("c__d", "2026-01-01T00:00:00Z"), evDecided, evStarted}, says("The whole answer."),
		[]string{sourcesEvent(goodSources), evDone})})
	s.stuck(t, "run_1", stateRunning, "x", nil)
	_, round := recovery(s, h)
	round()
	if it := s.get("run_1"); s.written() != "run_1 — finished" || it.Summary != "Files delivered: a.docx\n\nThe whole answer." || len(it.Sources) != 2 {
		t.Errorf("written %q: %q, %d sources", s.written(), it.Summary, len(it.Sources))
	}
	if !reflect.DeepEqual(s.marks, []string{"run_1[0c9d4e7a-51b2-4f6e-8a3d-2e6b9c1f7d05] [2]"}) {
		t.Errorf("marks: %v", s.marks)
	}
	// a surface before the interruption is still told at the end, as by the live follower
	h.Set("run_2", runstest.Run{Status: "COMPLETED", FinishedAt: longAgo(), Events: []string{evStarted, `{"type":"ACTIVITY_SNAPSHOT","activityType":"a2ui-surface","content":{}}`, evAsks("a__b", "2026-01-01T00:00:00Z"), evDecided, evStarted, evDone}})
	s.stuck(t, "run_2", stateRunning, "x", nil)
	round()
	if it := s.get("run_2"); it.Summary != surfaceSummary {
		t.Errorf("the surface: %q", it.Summary)
	}
}

// A run that waits for its member: the item says what the run asks now, and the reading does not hang on the silent stream.
func TestARunThatWaitsForItsMemberSaysSo(t *testing.T) {
	const soon, past = "2999-01-01T09:30:00.123456789Z", "2026-01-01T00:00:00Z"
	overdue := time.Now().Add(-time.Minute)
	first := []string{evStarted, evAsks("first__tool", past)}
	second := join(first, []string{evDecided, evStarted, evAsks("second__tool", soon)})
	for name, c := range map[string]struct {
		state, summary string
		due            *time.Time
		events         []string
		want           string // the tool the item names; "" = nothing is written
	}{
		"said to be running":                   {stateRunning, "x", nil, []string{evStarted, evAsks("first__tool", soon)}, "first__tool"},
		"said to be lost":                      {stateUnavailable, "The workspace could not follow run run_1.", nil, second, "second__tool"},
		"waiting, by now for another request":  {stateAwaiting, "x", &overdue, second, "second__tool"},
		"one of two decided":                   {stateRunning, "x", nil, []string{evStarted, evAsks("first__tool", soon), evDecided}, "first__tool"},
		"already said":                         {stateAwaiting, "x", nil, second, ""},
		"decided since the status was read":    {stateRunning, "x", nil, []string{evStarted, evAsks("first__tool", soon), evDecided, evStarted}, ""},
		"ended since the status was read":      {stateRunning, "x", nil, join(first, []string{evDecided, evStarted, evDone}), ""},
		"more than a page after the first one": {stateRunning, "x", nil, join(first, []string{evDecided, evStarted}, repeat(`{"type":"TEXT_MESSAGE_START"}`, eventsPage+10), []string{evAsks("second__tool", soon)}), "second__tool"},
	} {
		h, s := runstest.New(t), newTable()
		h.Set("run_1", runstest.Run{Status: "AWAITING_INPUT", Events: c.events})
		s.stuck(t, "run_1", c.state, c.summary, c.due)
		f, round := recovery(s, h)
		round()
		it := s.get("run_1")
		if c.want == "" {
			if s.written() != "" {
				t.Errorf("%s: written %s", name, s.written())
			}
		} else if it.Title != "Ask — awaiting confirmation" || !strings.Contains(it.Summary, "call "+c.want+" and") || it.DueAt == nil {
			t.Errorf("%s: %q %q %v", name, it.Title, it.Summary, it.DueAt)
		}
		if w := f.rounds.waiting(bob); len(w) != 0 {
			t.Errorf("%s: a healthy run is left out", name)
		}
	}
	// D128: an item that waits for an answer is looked at again when its time is over, as one that waits for a confirmation; one without a time is not
	for name, c := range map[string]struct {
		due  *time.Time
		want string
	}{"its time is over": {&overdue, "run_1 — awaiting confirmation"}, "it has none": {nil, ""}} {
		h, s := runstest.New(t), newTable()
		h.Set("run_1", runstest.Run{Status: "AWAITING_INPUT", Events: join([]string{evStarted}, waits(asks("call_1", 1, past)), []string{evStarted, evAsks("second__tool", soon)})})
		s.stuck(t, "run_1", stateInput, "x", c.due)
		_, round := recovery(s, h)
		round()
		if s.written() != c.want {
			t.Errorf("waiting for an answer, %s: written %q", name, s.written())
		}
	}
	// the same words again are not written: the request has expired, and idp-host has not gone on yet
	h, s := runstest.New(t), newTable()
	h.Set("run_1", runstest.Run{Status: "AWAITING_INPUT", Events: []string{evStarted, evAsks("a__b", "2026-01-01T00:00:00.123456789Z")}})
	s.stuck(t, "run_1", stateRunning, "x", nil)
	_, round := recovery(s, h)
	round()
	round()
	if s.written() != "run_1 — awaiting confirmation" {
		t.Errorf("written: %s", s.written())
	}
}

func repeat(s string, n int) (out []string) {
	for range n {
		out = append(out, s)
	}
	return out
}

func TestARunThatGoesOnIsRunning(t *testing.T) {
	for _, status := range []string{"QUEUED", "RUNNING", "AWAITING_SUBAGENT"} {
		for state, want := range map[string]string{stateAwaiting: "run_1 — running", stateInput: "run_1 — running", stateRunning: "", stateUnavailable: ""} {
			h, s := runstest.New(t), newTable()
			h.Set("run_1", runstest.Run{Status: status, Events: []string{evStarted}})
			s.stuck(t, "run_1", state, "x", nil)
			_, round := recovery(s, h)
			round()
			if s.written() != want || len(h.Requests("/events")) != 0 {
				t.Errorf("%s, the item says%s: written %q, %v", status, state, s.written(), h.Requests(""))
			}
		}
	}
}

// R13: what a live follower wrote after the recovery had read the item is not undone.
func TestTheRecoveryDoesNotUndoWhatWasWrittenMeanwhile(t *testing.T) {
	for name, c := range map[string]struct{ status, state, meanwhile string }{
		"running over awaiting":  {"AWAITING_INPUT", stateAwaiting, stateRunning},
		"awaiting over running":  {"RUNNING", stateInput, stateAwaiting},
		"lost while it was read": {"AWAITING_INPUT", stateRunning, stateUnavailable},
	} {
		h, s := runstest.New(t), newTable()
		h.Set("run_1", runstest.Run{Status: c.status, Events: []string{evStarted, evAsks("a__b", "2999-01-01T00:00:00Z")}})
		past := time.Now().Add(-time.Minute)
		s.stuck(t, "run_1", c.state, "x", &past)
		f, round := recovery(s, h)
		s.before = func() { f.put(runOf("run_1"), c.meanwhile, "by the live follower", nil, nil) }
		round()
		if it := s.get("run_1"); it.Title != "Ask"+c.meanwhile || it.Summary != "by the live follower" {
			t.Errorf("%s: %q %q, written %q", name, it.Title, it.Summary, s.written())
		}
	}
}

// The credential is fetched only when there is something to look at, reaches idp-host only, and no log line and no item.
func TestTheCredentialIsFetchedOnlyWhenNeededAndKeptNowhere(t *testing.T) {
	const secret = "tok-secret-1"
	h, s := runstest.New(t), newTable()
	var log bytes.Buffer
	f, _ := recovery(s, h)
	f.Log = slog.New(slog.NewTextHandler(&log, nil))
	fetched := 0
	bearer := func() (string, error) { fetched++; return secret, nil }
	run := func(b func() (string, error)) {
		f.RecoverRuns(bob, b)
		waitFor(t, "the round", func() bool { return f.rounds.busy() == 0 })
	}
	run(bearer)
	if fetched != 0 {
		t.Error("fetched for an empty round")
	}
	s.stuck(t, "run_1", stateRunning, "x", nil)
	s.stuck(t, "bad\nlevel=ERROR msg=forged", stateRunning, "x", nil)
	h.Set("run_1", finished("ok"))
	h.Before = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "bad") {
			w.WriteHeader(403)
			return true
		}
		return false
	}
	run(func() (string, error) { return "", errors.New("expired") })
	if len(h.Requests("")) != 0 {
		t.Error("asked without a credential")
	}
	run(bearer)
	if fetched != 1 || fmt.Sprint(h.Tokens()) != "["+secret+"]" || s.get("run_1").Title != "Ask — finished" {
		t.Errorf("fetched %d, %v, %s", fetched, h.Tokens(), s.written())
	}
	if strings.Contains(log.String(), secret) || strings.Count(log.String(), "\n") != 1 || !strings.Contains(log.String(), "HTTP 403") {
		t.Errorf("the log: %s", log.String())
	}
	if strings.Contains(string(mustJSON(t, s.get("run_1"))), secret) {
		t.Error("the item holds the credential")
	}
}
