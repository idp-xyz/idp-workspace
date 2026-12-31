package runs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// An item whose follower was lost (a restart, a cut stream, a token that expired while the run waited) is brought up to date while its member is
// here, with the credential of the member's own request (ADR-0001 D71-D73). The recovery and a live follower, possibly in another replica, may
// write the same item: the rule below keeps them from undoing each other.

// goneSummary is the summary of a run that idp-host no longer has. Such an item is settled: nothing looks for its run again.
const goneSummary = "The run is no longer on idp-host."

// How much an item says of its run. A run's item only moves up (D71).
const (
	tierUnknown     = iota // not an end the follower writes: an erased item, a form of a later version
	tierUnfinished         // running, awaiting confirmation, waiting for input
	tierUnavailable        // the workspace could not follow the run, or the run is gone
	tierEnded              // finished, failed
)

// splitTitle is a run item's title without the state at its end, and the state.
func splitTitle(title string) (base, state string) {
	for _, s := range []string{stateRunning, stateAwaiting, stateInput, stateFinished, stateFailed, stateUnavailable} {
		if b, ok := strings.CutSuffix(title, s); ok {
			return b, s
		}
	}
	return title, ""
}

func tierOf(title string) int {
	switch _, state := splitTitle(title); state {
	case stateRunning, stateAwaiting, stateInput:
		return tierUnfinished
	case stateUnavailable:
		return tierUnavailable
	case stateFinished, stateFailed:
		return tierEnded
	}
	return tierUnknown
}

// forward is the rule for the follower's writes: it says whether in may replace the stored item. The first end stays (both sides read the same
// events), "no longer on idp-host" is not replaced by "could not follow", and what says the same is not written again.
func forward(in postgres.ItemInput) func(*workspace.InboxItem) bool {
	return func(stored *workspace.InboxItem) bool {
		was, is := tierOf(stored.Title), tierOf(in.Title)
		switch {
		case was == tierUnknown || is < was:
			return false
		case is > was:
			return true
		case was == tierEnded || (was == tierUnavailable && stored.Summary == goneSummary):
			return false
		}
		return !sameWords(stored, in)
	}
}

// unchangedSince is the rule for a recovery's write of a run that has not ended: the item must still be the one the recovery read, so that it
// does not undo what a live follower has written since. A "result unavailable" is taken back this way when idp-host says that the run waits for
// its member: whoever wrote it has stopped following.
func unchangedSince(version int, in postgres.ItemInput) func(*workspace.InboxItem) bool {
	return func(stored *workspace.InboxItem) bool {
		return stored.Version == version && (tierOf(stored.Title) == tierUnfinished || tierOf(stored.Title) == tierUnavailable) && !sameWords(stored, in)
	}
}

func sameWords(stored *workspace.InboxItem, in postgres.ItemInput) bool {
	due := func(t *time.Time) time.Time { // as the column keeps it: idp-host's times are finer than a microsecond
		if t == nil {
			return time.Time{}
		}
		return t.Truncate(time.Microsecond)
	}
	return stored.Title == in.Title && stored.Summary == in.Summary && due(stored.DueAt).Equal(due(in.DueAt))
}

// StuckRuns is the part of the store that finds the items to look at.
type StuckRuns interface {
	StuckRuns(ctx context.Context, tenant, workspaceID, subject string, q postgres.StuckRunQuery) ([]postgres.StuckRun, error)
}

// Recovery holds the limits of the recovery; zero values are the defaults.
type Recovery struct {
	Every      time.Duration // between two rounds of a member in a workspace: 60 s
	Rounds     int           // at the same time, of all members: 4
	Runs       int           // looked at in a round: 20
	Replays    int           // whose events are read in a round: 5
	Settle     time.Duration // how long ago a run must have ended, so that a live follower writes its end first: 30 s
	Retry      time.Duration // how long a run that cannot be read is left out: 5 min
	StatusWait time.Duration // for a run's status: 10 s
	ReplayWait time.Duration // for a run's events: 20 s
	MaxAge     time.Duration // of an item's last change: 30 days
}

func (l Recovery) withDefaults() Recovery {
	for _, d := range []struct {
		v   *time.Duration
		def time.Duration
	}{{&l.Every, time.Minute}, {&l.Settle, 30 * time.Second}, {&l.Retry, 5 * time.Minute}, {&l.StatusWait, 10 * time.Second}, {&l.ReplayWait, 20 * time.Second}, {&l.MaxAge, 30 * 24 * time.Hour}} {
		if *d.v <= 0 {
			*d.v = d.def
		}
	}
	for _, n := range []struct {
		v   *int
		def int
	}{{&l.Rounds, 4}, {&l.Runs, 20}, {&l.Replays, 5}} {
		if *n.v <= 0 {
			*n.v = n.def
		}
	}
	return l
}

// Member is whose items a round looks at, and where.
type Member struct{ Tenant, Workspace, Subject string }

// rounds counts the rounds of this process: one at a time for a member in a workspace, Every apart, at most Rounds in all; and it remembers which
// runs could not be read. Everything it keeps is dropped once it no longer decides anything. The zero value is ready.
type rounds struct {
	mu      sync.Mutex
	active  map[Member]bool
	last    map[Member]time.Time            // the end of the member's last round
	retry   map[Member]map[string]time.Time // run -> not before
	warned  map[Member]map[string]time.Time // run -> its last failure of the kind that may be idp-host's or its own (D82)
	nowFunc func() time.Time                // tests
}

// warningAge is how long a warning counts when its run is not looked at again.
const warningAge = time.Hour

func (r *rounds) now() time.Time {
	if r.nowFunc != nil {
		return r.nowFunc()
	}
	return time.Now()
}

// begin takes a place for a round of m. A round that the common limit refuses is not counted as the member's.
func (r *rounds) begin(m Member, l Recovery) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for k, t := range r.last {
		if now.Sub(t) >= l.Every {
			delete(r.last, k)
		}
	}
	for k, runs := range r.retry {
		for run, t := range runs {
			if !now.Before(t) {
				delete(runs, run)
			}
		}
		if len(runs) == 0 {
			delete(r.retry, k)
		}
	}
	for k, runs := range r.warned {
		for run, t := range runs {
			if now.Sub(t) >= warningAge {
				delete(runs, run)
			}
		}
		if len(runs) == 0 {
			delete(r.warned, k)
		}
	}
	if _, recent := r.last[m]; recent || r.active[m] || len(r.active) >= l.Rounds {
		return false
	}
	if r.active == nil {
		r.active = map[Member]bool{}
	}
	r.active[m] = true
	return true
}

func (r *rounds) end(m Member) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.active, m)
	if r.last == nil {
		r.last = map[Member]time.Time{}
	}
	r.last[m] = r.now()
}

// later leaves a run of the member out for a while.
func (r *rounds) later(m Member, run string, wait time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retry == nil {
		r.retry = map[Member]map[string]time.Time{}
	}
	if r.retry[m] == nil {
		r.retry[m] = map[string]time.Time{}
	}
	r.retry[m][run] = r.now().Add(wait)
}

// warn notes a failure that may be idp-host's or the run's own, and says whether the run had one before that it has not been read since (D82).
func (r *rounds) warn(m Member, run string) (again bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.warned == nil {
		r.warned = map[Member]map[string]time.Time{}
	}
	if r.warned[m] == nil {
		r.warned[m] = map[string]time.Time{}
	}
	_, again = r.warned[m][run]
	r.warned[m][run] = r.now()
	return again
}

// read takes the run's warning back: it was read.
func (r *rounds) read(m Member, run string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.warned[m], run)
	if len(r.warned[m]) == 0 {
		delete(r.warned, m)
	}
}

// waiting are the runs of the member that are left out now.
func (r *rounds) waiting(m Member) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for run, t := range r.retry[m] {
		if r.now().Before(t) {
			out = append(out, run)
		}
	}
	return out
}

// RecoverRuns asks for a round over the member's items and returns at once; whether one starts is for the limits to say. The round is detached
// from the caller's request. bearer gives the credential of the member's request for idp-host; it is asked only when there is something to look at.
func (f *Follower) RecoverRuns(m Member, bearer func() (string, error)) {
	l := f.Recovery.withDefaults()
	if f.Stuck == nil || !f.rounds.begin(m, l) {
		return
	}
	go func() {
		defer f.rounds.end(m)
		f.recoverRound(m, l, bearer)
	}()
}

func (f *Follower) recoverRound(m Member, l Recovery, bearer func() (string, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	stuck, err := f.Stuck.StuckRuns(ctx, m.Tenant, m.Workspace, m.Subject, postgres.StuckRunQuery{Producer: Producer,
		Suffixes: []string{stateRunning, stateAwaiting, stateInput, stateUnavailable}, Settled: goneSummary, Skip: f.rounds.waiting(m), Since: time.Now().Add(-l.MaxAge), Limit: l.Runs})
	cancel()
	if err != nil {
		if f.Log != nil {
			f.Log.Warn("the run items to bring up to date were not read", "error", err)
		}
		return
	}
	if len(stuck) == 0 {
		return
	}
	token, err := bearer()
	if err != nil { // the member's token has expired: their next request brings another
		return
	}
	replays := l.Replays
	for _, s := range stuck {
		base, _ := splitTitle(s.Title)
		r := Run{Tenant: m.Tenant, Workspace: m.Workspace, Subject: m.Subject, Token: token, RunID: s.RunID, Thread: s.Thread, Title: base, Entities: s.Entities}
		read, err := f.Recover(r, s, replays > 0)
		if read {
			replays--
		}
		if err == nil {
			f.rounds.read(m, s.RunID)
			continue
		}
		if f.Log != nil {
			f.Log.Info("a run's item was not brought up to date", "run", r.RunID, "error", transport.Cause(err))
		}
		// D82: a run that failed this way before is set aside and the round goes on, so that it does not end every round in front of the others.
		// When idp-host is down, each round ends at the next run that has no warning yet, and all are looked at again within Retry of its return.
		if hostTrouble(err) && !(mayBeTheRuns(err) && f.rounds.warn(m, s.RunID)) {
			return
		}
		f.rounds.later(m, s.RunID, l.Retry)
	}
}

// hostTrouble: the failure says something of idp-host or of the credential, not of this run, so the round is over and no run is
// blamed (but see mayBeTheRuns).
func hostTrouble(err error) bool {
	var he *hostError
	if !errors.As(err, &he) {
		return false
	}
	switch he.status {
	case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return he.status < 400 || he.status >= 500
}

// mayBeTheRuns: of the failures that end a round, a 5xx and no answer at all can be this one run's own; what is said of the credential or of a limit
// cannot.
func mayBeTheRuns(err error) bool {
	var he *hostError
	return errors.As(err, &he) && (he.status == 0 || he.status >= 500)
}

// Recover brings one item up to date with what idp-host says of its run (D73). Nothing is written when that could not be read (err), nor when the
// item already says it. mayRead allows reading the run's events; read reports that they were asked for.
func (f *Follower) Recover(r Run, s postgres.StuckRun, mayRead bool) (read bool, err error) {
	l := f.Recovery.withDefaults()
	_, state := splitTitle(s.Title)
	status, finishedAt, err := f.runStatus(r, l.StatusWait)
	if err != nil {
		return false, err
	}
	correct := func(state, summary string, due *time.Time) {
		in := f.item(r, state, summary)
		in.DueAt = due
		in.Allow = unchangedSince(s.Version, in)
		f.write(r, in, nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), l.ReplayWait)
	defer cancel()
	switch status {
	case statusGone:
		f.put(r, stateUnavailable, goneSummary, nil, nil)
	case "QUEUED", "RUNNING", "AWAITING_SUBAGENT":
		if state == stateAwaiting || state == stateInput {
			correct(stateRunning, startedSummary(r), nil)
		}
	case "AWAITING_INPUT":
		overdue := (state == stateAwaiting || state == stateInput) && s.DueAt != nil && s.DueAt.Before(time.Now()) // it may wait for another request by now
		if !mayRead || !(state == stateRunning || state == stateUnavailable || overdue) {
			return false, nil
		}
		waits, _, err := f.lastInterruption(ctx, r)
		if err != nil {
			return true, err
		}
		if waits != nil {
			correct(awaiting(r, waits))
		}
		return true, nil
	case "COMPLETED", "FAILED", "CANCELED":
		if !mayRead || time.Since(finishedAt) < l.Settle {
			return false, nil
		}
		out, withheld, unopenable, err := f.replay(ctx, r)
		if err != nil {
			return true, err // not finish: it would say "result unavailable" of a run whose end is there to be read
		}
		f.finish(r, out, nil)
		if f.Files != nil && (len(withheld) > 0 || len(unopenable) > 0) { // once, and whole: a part would replace what is there
			mctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := f.Files.MarkRunFiles(mctx, r.Tenant, r.RunID, withheld, unopenable); err != nil && f.Log != nil && !deleted(err) {
				f.Log.Warn("the run's files were not marked", "run", r.RunID, "error", err)
			}
		}
		return true, nil
	default:
		return false, errors.New("idp-host gave the run a status that is not known")
	}
	return false, nil
}

// statusGone stands for idp-host's own answer that it does not have the run.
const statusGone = "GONE"

// runStatus reads the run's status. Only a 404 in idp-host's own words says that the run is gone; any other refusal is an error.
func (f *Follower) runStatus(r Run, wait time.Duration) (status string, finishedAt time.Time, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	resp, err := f.get(ctx, r, "", "application/json")
	if err != nil {
		return "", time.Time{}, err
	}
	defer resp.Body.Close()
	var body struct {
		Status     string    `json:"status"`
		FinishedAt time.Time `json:"finishedAt"`
		Error      struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	bad := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body)
	switch {
	case resp.StatusCode == http.StatusNotFound && bad == nil && body.Error.Code == "NOT_FOUND":
		return statusGone, time.Time{}, nil
	case resp.StatusCode != http.StatusOK:
		return "", time.Time{}, &hostError{resp.StatusCode}
	case bad != nil || body.Status == "": // not idp-host's answer
		return "", time.Time{}, &hostError{resp.StatusCode}
	}
	return body.Status, body.FinishedAt, nil
}

// replay reads the events of a run that has ended, from the first to its end. idp-host closes the stream at every RUN_FINISHED, an interruption's
// too, so the reading goes on after the last event; nothing is written on the way.
func (f *Follower) replay(ctx context.Context, r Run) (out outcome, withheld []string, unopenable []int, err error) {
	note := func(w []string, u []int) { withheld, unopenable = mergeStrings(withheld, w), mergeInts(unopenable, u) }
	for {
		last, surface := out.last, out.surface
		out, err = f.readWith(ctx, r, last, out.text, out.files, note, nil)
		out.surface = out.surface || surface
		if err != nil || out.waiting == nil {
			return out, withheld, unopenable, err
		}
		if out.last <= last {
			return out, nil, nil, errNoResume
		}
	}
}

// lastInterruption is what a run that waits for its member asks now; nil when the run has gone on since its status was read. After the last
// interruption an event stream stays open and silent, so what follows an interruption is first read as a page, which is answered at once. at is the
// interruption's event.
func (f *Follower) lastInterruption(ctx context.Context, r Run) (waits []interrupt, at int64, err error) {
	var last int64
	for {
		out, err := f.readWith(ctx, r, last, "", nil, nil, nil)
		if err != nil || out.waiting == nil {
			return nil, 0, err
		}
		if out.last <= last {
			return nil, 0, errNoResume
		}
		last = out.last
		types, more, err := f.eventTypes(ctx, r, last)
		if err != nil {
			return nil, 0, err
		}
		if more || slices.Contains(types, "RUN_FINISHED") || slices.Contains(types, "RUN_ERROR") {
			continue
		}
		if slices.Contains(types, "RUN_STARTED") { // decided a moment ago: its stream would stay open for as long as the run goes on
			return nil, 0, nil
		}
		return out.waiting, last, nil // nothing, or a decision on one of several calls: the others still wait
	}
}

// eventsPage is how many events eventTypes asks for: idp-host's own default.
const eventsPage = 500

// eventTypes lists the types of the events after an event id, a page of them; more says that the page is full.
func (f *Follower) eventTypes(ctx context.Context, r Run, after int64) (types []string, more bool, err error) {
	resp, err := f.get(ctx, r, "/events?after="+strconv.FormatInt(after, 10)+"&limit="+strconv.Itoa(eventsPage), "application/json")
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false, &hostError{resp.StatusCode}
	}
	var page struct {
		Events []struct {
			Type string `json:"type"`
		} `json:"events"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&page); err != nil {
		return nil, false, errors.New("idp-host's page of events cannot be read")
	}
	for _, e := range page.Events {
		types = append(types, e.Type)
	}
	return types, len(page.Events) >= eventsPage, nil
}
