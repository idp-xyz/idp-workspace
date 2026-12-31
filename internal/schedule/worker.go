package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/actions"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/runs"
	"idp-workspace/internal/schema"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

const (
	// Late is how long after its time a firing may still start.
	Late = time.Hour
	// hold is how long a firing is one worker's without a word from it; keepEvery is how often it gives one.
	hold      = 50 * time.Second
	keepEvery = 30 * time.Second
	keepRetry = 5 * time.Second

	fullAgain   = 15 * time.Second // a firing that waits for a place looks again
	againFirst  = 15 * time.Second // one that did not get through, doubling to
	againMax    = 2 * time.Minute
	topUpAgain  = 20 * time.Second
	topUpLeast  = 5 * time.Second
	lookAgain   = 5 * time.Minute // a run without a credential of the member's: whether it may still go on
	retained    = 30 * 24 * time.Hour
	upkeepEvery = time.Minute
	atOnce      = 256 // firings one process has at the same time
	perPass     = 20  // of one tenant
)

// Worker registers what is due, starts it and follows it to its end (ADR-0001 D131). There may be one in every replica: a firing is the worker's that has
// it under its mark, and every write asks for the mark.
type Worker struct {
	Store    *postgres.Store
	Grants   *Grants
	Dispatch *dispatch.Dispatcher
	Runs     *runs.Follower
	Limits   postgres.ScheduleLimits
	Log      *slog.Logger
	// Count is told of every firing that started or ended: its state and its code.
	Count func(state, code string)
	Now   func() time.Time
	After func(d time.Duration) <-chan time.Time
	// Interval is how often it looks for work when nothing kicks it; 0 = 5 seconds.
	Interval time.Duration

	once sync.Once
	kick chan struct{}
	busy sync.WaitGroup
	have atomic.Int64
}

func (w *Worker) init() { w.once.Do(func() { w.kick = make(chan struct{}, 1) }) }

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) after(d time.Duration) <-chan time.Time {
	if w.After != nil {
		return w.After(d)
	}
	return time.After(d)
}

func (w *Worker) log() *slog.Logger { return cmp.Or(w.Log, slog.Default()) }

func (w *Worker) count(state, code string) {
	if w.Count != nil {
		w.Count(state, code)
	}
}

// Kick has it look for work now.
func (w *Worker) Kick() {
	w.init()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Run works until ctx ends, and returns when nothing is in hand any more: what was is given up at once, for another replica to go on with.
func (w *Worker) Run(ctx context.Context) {
	w.init()
	w.busy.Add(1)
	go func() { // the identity provider may be slow; what is due does not wait for it
		defer w.busy.Done()
		for ctx.Err() == nil {
			w.Upkeep(ctx)
			select {
			case <-ctx.Done():
			case <-w.after(upkeepEvery):
			}
		}
	}()
	for ctx.Err() == nil {
		w.Once(ctx)
		select {
		case <-ctx.Done():
		case <-w.after(cmp.Or(w.Interval, 5*time.Second)):
		case <-w.kick:
		}
	}
	w.busy.Wait()
}

// Upkeep looks after the grants, and deletes what is old.
func (w *Worker) Upkeep(ctx context.Context) {
	w.tenants(ctx, func(tenant string) error {
		return errors.Join(w.Grants.Maintain(ctx, tenant), w.Store.PurgeSchedules(ctx, tenant, w.now().Add(-retained)))
	})
}

func (w *Worker) tenants(ctx context.Context, f func(tenant string) error) {
	tenants, err := w.Store.Tenants(ctx)
	if err != nil && ctx.Err() == nil {
		w.log().Warn("schedules: the tenants could not be listed", "cause", transport.Cause(err))
	}
	for _, t := range tenants {
		if ctx.Err() != nil {
			return
		}
		if err := f(t); err != nil && ctx.Err() == nil {
			w.log().Warn("schedules: the work for a tenant was not done; it is tried again", "tenant", t, "cause", transport.Cause(err))
		}
	}
}

// Once makes one pass: what is due is registered, and every firing nobody has is taken in hand. It does not wait for those.
func (w *Worker) Once(ctx context.Context) {
	w.tenants(ctx, func(tenant string) error {
		for more := true; more; {
			var missed []*postgres.Firing
			var err error
			if missed, more, err = w.Store.RegisterFirings(ctx, tenant, perPass, Late); err != nil {
				return err
			}
			for _, f := range missed {
				w.count(f.Status, f.Code)
			}
		}
		room := min(perPass, atOnce-int(w.have.Load()))
		if room <= 0 {
			return nil
		}
		mine, err := w.Store.ClaimFirings(ctx, tenant, room, hold)
		if err != nil {
			return err
		}
		for _, f := range mine {
			w.have.Add(1)
			w.busy.Add(1)
			go func() {
				defer func() { w.have.Add(-1); w.busy.Done() }()
				(&hand{w: w, f: f, lastEvent: f.LastEvent}).work(ctx)
			}()
		}
		return nil
	})
}

// Wait waits until nothing is in hand.
func (w *Worker) Wait() { w.busy.Wait() }

// hand is one firing in a worker's hand.
type hand struct {
	w *Worker
	f *postgres.Firing

	mu        sync.Mutex
	lastEvent int64
	who       authorization.Principal // the member as the last refresh gave them; no token = none yet
	reason    string                  // why the run is being cancelled; "" = it is not
	spent     time.Time               // when the run's credential ends, as idp-host said last; zero = it did not
}

// The ways a firing leaves a hand before its end.
var errNoReading = errors.New("the member's grant is gone and the run cannot be read any more")

func (h *hand) member() authorization.Principal {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.who
}

func (h *hand) stopping() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reason
}

func (h *hand) work(ctx context.Context) {
	wctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	kept := make(chan struct{})
	go func() { defer close(kept); h.keep(wctx, stop) }()
	if h.f.Status == workspace.FiringRunning || h.start(wctx) {
		h.follow(wctx, stop)
	}
	lost := context.Cause(wctx) == postgres.ErrLeaseLost
	stop(nil)
	<-kept
	switch {
	case lost:
		h.leave(ctx)
	case ctx.Err() != nil: // this process ends: another goes on at once and not when the lease has run out
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = h.w.Store.PutBack(pctx, h.f, h.w.now(), false)
	}
}

// keep lengthens the lease and writes how far the stream was followed. Without the lease the work stops: what this worker would still write is refused, and
// what it would still ask idp-host for, another asks.
func (h *hand) keep(ctx context.Context, stop context.CancelCauseFunc) {
	until, wait := h.w.now().Add(hold), keepEvery
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.w.after(wait):
		}
		h.mu.Lock()
		last := h.lastEvent
		h.mu.Unlock()
		now := h.w.now()
		err := h.w.Store.KeepFiring(ctx, h.f, hold, last)
		switch {
		case err == nil:
			until, wait = now.Add(hold), keepEvery
		case errors.Is(err, postgres.ErrLeaseLost), !h.w.now().Before(until):
			stop(postgres.ErrLeaseLost)
			return
		default:
			wait = keepRetry
		}
	}
}

// leave is after the lease was lost. Usually another worker has the firing. When the member's erasure ended it, nobody else will end the run.
func (h *hand) leave(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	now, err := h.w.Store.FiringNow(ctx, h.f.Tenant, h.f.ID)
	if who := h.member(); err == nil && now.Code == workspace.PausedErased && who.Token != "" {
		if f := h.w.Dispatch.CancelRun(ctx, who, h.f.RunID); f != nil && f.Status != http.StatusNotFound {
			h.w.log().Warn("schedules: the run of an erased member could not be cancelled; it ends when its credential does", "run", h.f.RunID, "cause", transport.Cause(f.Cause), "code", f.Code)
		}
	}
}

// end writes the firing's end. A database that does not answer is asked again while the lease lasts; after that another worker finds what this one found.
func (h *hand) end(ctx context.Context, end postgres.FiringEnd) {
	for {
		err := h.w.Store.EndFiring(ctx, h.f, end)
		if err == nil {
			h.w.count(end.Status, end.Code)
			h.w.log().Info("schedules: a firing ended", "firing", h.f.ID, "schedule", h.f.ScheduleID, "status", end.Status, "code", end.Code)
			return
		}
		if errors.Is(err, postgres.ErrLeaseLost) {
			return
		}
		h.w.log().Warn("schedules: the end of a firing could not be written; it is tried again", "firing", h.f.ID, "cause", transport.Cause(err))
		select {
		case <-ctx.Done():
			return
		case <-h.w.after(keepRetry):
		}
	}
}

// again puts the firing off. When there is no time left it ends as over says.
func (h *hand) again(ctx context.Context, wait time.Duration, back bool, over postgres.FiringEnd) {
	next := h.w.now().Add(wait)
	if !next.Add(fullAgain).Before(h.f.DueAt.Add(Late)) { // taken up a little later than next, it would be too late, and why it waited forgotten
		h.end(ctx, over)
		return
	}
	if err := h.w.Store.PutBack(ctx, h.f, next, back); err != nil && !errors.Is(err, postgres.ErrLeaseLost) {
		h.w.log().Warn("schedules: a firing could not be put off; it is taken up when its lease ends", "firing", h.f.ID, "cause", transport.Cause(err))
	}
}

func (h *hand) backoff() time.Duration {
	d := againFirst
	for i := 1; i < h.f.Attempts && d < againMax; i++ {
		d *= 2
	}
	return min(d, againMax)
}

// unavailable is how a firing ends that nobody could start: no word about the schedule.
var unavailable = postgres.FiringEnd{Status: workspace.FiringFailed, Code: workspace.FiringUnavailable}

// notNow puts off a firing that something was in the way of, and says so to the operator.
func (h *hand) notNow(ctx context.Context, what string, err error) {
	if ctx.Err() != nil {
		return
	}
	h.w.log().Warn("schedules: a firing could not be started; it is tried again", "firing", h.f.ID, "what", what, "cause", transport.Cause(err))
	h.again(ctx, h.backoff(), false, unavailable)
}

// refusal is how a firing ends that may not run: skipped, or failed when it may have been sent already. What pauses the schedule is a code of a pause. The
// member is not told twice of a grant that is gone.
func (h *hand) refusal(code string) postgres.FiringEnd {
	end := postgres.FiringEnd{Status: workspace.FiringSkipped, Code: code, Quiet: slices.Contains(workspace.ScheduleResumedByGrant, code) ||
		slices.Contains([]string{workspace.FiringDeleted, workspace.FiringPaused, workspace.PausedErased}, code)}
	if h.f.Attempts > 0 {
		end.Status = workspace.FiringFailed
	}
	if slices.Contains(workspace.SchedulePausedCodes, code) {
		end.Pause = code
	}
	return end
}

// eligible asks whether the member may have a run going now, and gives their fresh credential. The refresh is always a real one: it is the only word of the
// identity provider's about a member who is not here. reason is why not; an error says that it cannot be told.
func (h *hand) eligible(ctx context.Context) (m *postgres.Membership, reason string, err error) {
	f, st := h.f, h.w.Store
	row, err := st.ScheduleGrant(ctx, f.Tenant, f.Subject)
	if err != nil {
		return nil, "", err
	}
	if row.Held {
		return nil, workspace.FiringHeld, nil
	}
	if gone, err := st.SubjectErased(ctx, f.Tenant, f.Subject); err != nil || gone {
		return nil, workspace.PausedErased, err
	}
	m, err = st.MembershipOf(ctx, f.Tenant, f.WorkspaceID, f.Subject)
	var se *postgres.Error
	switch {
	case errors.As(err, &se) && se.Code == "NOT_FOUND", err == nil && !m.Member:
		return nil, workspace.PausedNotMember, nil
	case err != nil:
		return nil, "", err
	}
	who, err := h.w.Grants.Token(ctx, f.Tenant, f.Subject)
	var none *NoGrant
	switch {
	case errors.As(err, &none):
		return nil, none.Code, nil
	case err != nil:
		return nil, "", err
	}
	h.mu.Lock()
	h.who = who
	h.mu.Unlock()
	if !who.Has(authorization.RoleMember) && !who.Has(authorization.RoleAdmin) {
		return nil, workspace.PausedForbidden, nil
	}
	return m, "", nil
}

// start brings the firing to a run, once: true when idp-host has it and it is written down. Everything is asked anew, nothing is believed of when the
// schedule was made.
func (h *hand) start(ctx context.Context) bool {
	f, st := h.f, h.w.Store
	sent := f.Attempts > 0 // idp-host may have the run
	late := !h.w.now().Before(f.DueAt.Add(Late))
	if !sent {
		if late {
			h.end(ctx, postgres.FiringEnd{Status: workspace.FiringSkipped, Code: workspace.FiringMissed})
			return false
		}
		verdict, err := st.PlaceFor(ctx, f, h.w.Limits)
		if err != nil {
			h.notNow(ctx, "its place", err)
			return false
		}
		if verdict != postgres.Reserved {
			h.noPlace(ctx, verdict)
			return false
		}
	}
	m, reason, err := h.eligible(ctx)
	if err != nil {
		h.notNow(ctx, "the check of its member", err)
		return false
	}
	if reason != "" {
		if sent {
			h.withdraw(ctx)
		}
		h.end(ctx, h.refusal(reason))
		return false
	}
	who := h.member()
	if sent {
		run, fl := h.w.Dispatch.FindRun(ctx, who, f.RunID)
		switch {
		case fl != nil:
			h.notNow(ctx, "the question whether it was started", cause(fl))
			return false
		case run != nil:
			return h.started(ctx, run.Result(http.StatusOK))
		case late && f.Status == workspace.FiringDue: // idp-host had no room for it
			h.end(ctx, postgres.FiringEnd{Status: workspace.FiringSkipped, Code: workspace.FiringBusy})
			return false
		case late:
			h.end(ctx, unavailable)
			return false
		}
	}
	sc, err := st.ScheduleOf(ctx, f)
	if code := codeOf(err); code == "NOT_FOUND" {
		h.end(ctx, h.refusal(workspace.FiringDeleted))
		return false
	} else if err != nil {
		h.notNow(ctx, "its schedule", err)
		return false
	}
	inst, contract, err := actions.Open(ctx, st, f.Tenant, m.Workspace.ID, m.Roles, sc.App, sc.Action)
	if err == nil {
		err = actions.Schedulable(contract, sc.Input)
	}
	if err == nil {
		err = actions.CheckInput(contract, sc.Input)
	}
	if err != nil {
		code := pausedBy(err)
		if code == "" {
			h.notNow(ctx, "the check of its action", err)
			return false
		}
		h.end(ctx, h.refusal(code))
		return false
	}
	digest, err := actions.Digest(sc.Input)
	if err != nil {
		h.end(ctx, h.refusal(workspace.PausedInvalidInput))
		return false
	}
	call := postgres.FiringCall{Name: sc.Name, TZ: sc.Rule.TZ, App: inst.App, AppVersion: inst.Version, Action: contract.Name, Target: contract.Target, InputDigest: digest}
	verdict, err := st.ReserveFiring(ctx, f, call, h.w.Limits)
	switch {
	case errors.Is(err, postgres.ErrLeaseLost):
		return false
	case err != nil:
		h.notNow(ctx, "its place", err)
		return false
	case verdict != postgres.Reserved:
		h.noPlace(ctx, verdict)
		return false
	}
	made, fl := h.w.Dispatch.Dispatch(ctx, dispatch.Request{InvocationID: f.ID, Principal: who, Workspace: m.Workspace, App: inst.App, AppVersion: inst.Version, Action: *contract,
		Input: sc.Input, FileFields: schema.FileFields(contract.Input), Thread: f.ThreadID, Unattended: true})
	if ctx.Err() != nil {
		return false
	}
	if fl == nil {
		return h.started(ctx, made)
	}
	// a refusal does not say that there is no run: the answer to an earlier request may have been lost, and a repeated one is told that its key is used
	run, unknown := h.w.Dispatch.FindRun(ctx, who, f.RunID)
	if run != nil {
		return h.started(ctx, run.Result(http.StatusOK))
	}
	h.refusedBy(ctx, fl, unknown == nil)
	return false
}

func cause(f *dispatch.Failure) error {
	return transport.Hide(f.Error(), cmp.Or[error](f.Cause, errors.New(f.Error())))
}

func codeOf(err error) string {
	var se *postgres.Error
	if errors.As(err, &se) {
		return se.Code
	}
	return ""
}

// noPlace is a firing that the database's own checks keep from starting: for now, when the places are taken, else for good.
func (h *hand) noPlace(ctx context.Context, verdict string) {
	if verdict == postgres.NoPlace {
		h.again(ctx, fullAgain, h.f.Attempts == 0, postgres.FiringEnd{Status: workspace.FiringSkipped, Code: workspace.FiringBusy})
		return
	}
	h.end(ctx, h.refusal(verdict))
}

// pausedBy is the code a schedule is paused with when its action may not be used any more; "" when the check itself failed.
func pausedBy(err error) string {
	var pb *transport.Problem
	if !errors.As(err, &pb) || pb.Cause != nil || pb.Status >= http.StatusInternalServerError {
		return ""
	}
	switch pb.Code {
	case "APP_NOT_INSTALLED":
		return workspace.PausedAppGone
	case "APP_REVOKED":
		return workspace.PausedAppRevoked
	case "ACTION_NOT_FOUND", "NOT_SCHEDULABLE":
		return workspace.PausedNotSchedulable
	case "FORBIDDEN":
		return workspace.PausedForbidden
	}
	return workspace.PausedInvalidInput
}

// refusedBy is a start that idp-host did not take. none: it has said that it has no such run.
func (h *hand) refusedBy(ctx context.Context, fl *dispatch.Failure, none bool) {
	h.w.log().Warn("schedules: idp-host did not take a firing", "firing", h.f.ID, "code", fl.Code, "status", fl.Status, "given", fl.Given(), "cause", transport.Cause(fl.Cause))
	refused := postgres.FiringEnd{Status: workspace.FiringFailed, Code: workspace.FiringRefused}
	switch {
	case !none:
		h.again(ctx, h.backoff(), false, unavailable)
	case fl.Status == http.StatusTooManyRequests:
		h.again(ctx, h.backoff(), true, postgres.FiringEnd{Status: workspace.FiringSkipped, Code: workspace.FiringBusy})
	case fl.Given() == "DELEGATION_REFUSED": // it says so too when the identity provider was not reached
		h.again(ctx, h.backoff(), false, refused)
	case fl.Status == http.StatusNotFound, fl.Status == http.StatusGone, fl.Status == http.StatusUnprocessableEntity: // no release, or an idp-host that is older than the option
		h.end(ctx, refused)
	case fl.Outcome() != dispatch.OutcomeRefused, fl.Status == http.StatusUnauthorized, fl.Status == http.StatusRequestTimeout, fl.Status == http.StatusConflict:
		h.again(ctx, h.backoff(), false, unavailable)
	default:
		refused.Counts = true
		h.end(ctx, refused)
	}
}

// withdraw ends a run that may have been started and that nobody may have any more. It needs a credential, which only a refresh that works gives.
func (h *hand) withdraw(ctx context.Context) {
	who := h.member()
	if who.Token == "" {
		var err error
		if who, err = h.w.Grants.Token(ctx, h.f.Tenant, h.f.Subject); err != nil {
			return
		}
	}
	if fl := h.w.Dispatch.CancelRun(ctx, who, h.f.RunID); fl != nil && fl.Status != http.StatusNotFound {
		h.w.log().Warn("schedules: a run that may not go on could not be cancelled; it ends when its credential does", "run", h.f.RunID, "code", fl.Code, "cause", transport.Cause(fl.Cause))
	}
}

// started writes down that idp-host has the run.
func (h *hand) started(ctx context.Context, run json.RawMessage) bool {
	f := h.f
	v := workspace.Invocation{ID: f.ID, WorkspaceID: f.WorkspaceID, Subject: f.Subject, App: f.Call.App, AppVersion: f.Call.AppVersion, Action: f.Call.Action, InputDigest: f.Call.InputDigest,
		Target: f.Call.Target, Status: workspace.InvocationSucceeded, Result: run}
	for {
		err := h.w.Store.StartedFiring(ctx, f, v)
		switch {
		case err == nil:
			h.w.count(workspace.FiringRunning, "")
			h.w.log().Info("schedules: a firing started", "firing", f.ID, "schedule", f.ScheduleID, "run", f.RunID)
			return true
		case codeOf(err) == "GONE": // the conversation was erased while the run was being started
			h.withdraw(ctx)
			h.end(ctx, postgres.FiringEnd{Status: workspace.FiringFailed, Code: workspace.FiringDeleted, Quiet: true})
			return false
		case errors.Is(err, postgres.ErrLeaseLost):
			h.leave(ctx)
			return false
		}
		h.w.log().Warn("schedules: a run that was started could not be written down; it is tried again", "run", f.RunID, "cause", transport.Cause(err))
		select {
		case <-ctx.Done():
			return false
		case <-h.w.after(keepRetry):
		}
	}
}

// leased writes the run's item under the firing's lease: one who has lost it does not write over what the next one has written.
type leased struct {
	runs.Items
	lease *postgres.FiringLease
	stop  context.CancelCauseFunc
}

func (l leased) PutItem(ctx context.Context, tenant, workspaceID, producer string, in postgres.ItemInput) (*workspace.InboxItem, bool, error) {
	in.Lease = l.lease
	it, created, err := l.Items.PutItem(ctx, tenant, workspaceID, producer, in)
	if errors.Is(err, postgres.ErrLeaseLost) {
		l.stop(postgres.ErrLeaseLost)
	}
	return it, created, err
}

// follow is a run's life in this hand: its events become its item, its credential is renewed, and its end is the firing's.
func (h *hand) follow(ctx context.Context, stop context.CancelCauseFunc) {
	f := h.f
	items := leased{Items: h.w.Store, lease: f.LeaseOf(), stop: stop}
	run := runs.Run{Tenant: f.Tenant, Workspace: f.WorkspaceID, Subject: f.Subject, RunID: f.RunID, Thread: f.ThreadID, Title: f.Title()}
	tctx, enough := context.WithCancel(ctx)
	topped := make(chan struct{})
	go func() { defer close(topped); h.topUps(tctx) }()
	how, err := h.w.Runs.Watch(ctx, runs.Watched{Run: run, After: f.LastEvent, Items: items, Now: h.w.now, Wait: h.w.after,
		Bearer: func(ctx context.Context, renew bool) (string, error) { return h.reading(ctx, renew, stop) },
		Seen: func(n int64) {
			h.mu.Lock()
			h.lastEvent = max(h.lastEvent, n)
			h.mu.Unlock()
		}})
	enough()
	<-topped
	reason := h.stopping()
	if err != nil {
		if context.Cause(ctx) != errNoReading {
			return
		}
		h.w.Runs.Unfollowed(items, run, errNoReading)
		// ctx has ended with the reading; the firing's end is still this hand's to write
		ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		h.end(ectx, h.refusal(cmp.Or(reason, workspace.PausedNoGrant)))
		return
	}
	end := postgres.FiringEnd{Status: workspace.FiringDone}
	switch {
	case how == runs.EndCompleted:
	case reason != "":
		end = h.refusal(reason)
	case how == runs.EndCancelled:
		end.Code, end.Quiet = workspace.FiringCancelled, true
	case how == runs.EndGone:
		end.Code, end.Quiet = workspace.FiringDeleted, true
	case how == runs.EndLost:
		end = postgres.FiringEnd{Status: workspace.FiringFailed, Code: workspace.FiringLost}
	case h.starved(): // nobody could renew its credential: it did not fail by itself
		end = unavailable
	default:
		end = postgres.FiringEnd{Status: workspace.FiringFailed, Code: workspace.FiringRunFailed, Counts: true}
	}
	h.end(ctx, end)
}

func (h *hand) starved() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.spent.IsZero() && !h.w.now().Before(h.spent)
}

// reading is the credential the run's events are read with. It need not be fresh: when the grant is gone, the last one still reads how the run ended.
func (h *hand) reading(ctx context.Context, renew bool, stop context.CancelCauseFunc) (string, error) {
	last := h.member()
	usable := !renew && last.Token != "" && time.Until(last.Expires) > 0
	if h.stopping() == "" || !usable {
		get := h.w.Grants.ReadToken
		if renew {
			get = h.w.Grants.Token
		}
		who, err := get(ctx, h.f.Tenant, h.f.Subject)
		var none *NoGrant
		switch {
		case err == nil:
			last = who
			h.mu.Lock()
			h.who = who
			h.mu.Unlock()
		case errors.As(err, &none) && !usable:
			h.mu.Lock()
			h.reason = cmp.Or(h.reason, none.Code)
			h.mu.Unlock()
			stop(errNoReading)
			return "", err
		case !usable:
			return "", err
		}
	}
	return h.w.Dispatch.Host.Bearer(last)
}

// topUps renews the run's credential at half of its life, for as long as the member may have the run going. It asks once right after the start, which is
// how it learns how long the first one lasts. An identity provider or an idp-host that does not answer says nothing about the grant.
func (h *hand) topUps(ctx context.Context) {
	needs := true
	for {
		wait := topUpAgain
		_, reason, err := h.eligible(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			h.w.log().Warn("schedules: whether a run may go on could not be asked; its credential is not renewed yet", "run", h.f.RunID, "cause", transport.Cause(err))
		case reason != "":
			h.giveUp(ctx, reason)
			return
		case !needs:
			wait = lookAgain
		default:
			expires, fl := h.w.Dispatch.TopUp(ctx, h.member(), h.f.RunID)
			switch {
			case ctx.Err() != nil:
				return
			case fl == nil && expires == nil:
				needs, wait = false, lookAgain
			case fl == nil:
				wait = max(expires.Sub(h.w.now())/2, topUpLeast)
				h.mu.Lock()
				h.spent = *expires
				h.mu.Unlock()
			case fl.Given() == "RUN_ENDED", fl.Status == http.StatusNotFound:
				return
			case fl.Status == http.StatusConflict: // idp-host does not renew this run's: it ends with the credential it has
				h.w.log().Warn("schedules: idp-host does not renew the credential of a run", "run", h.f.RunID, "given", fl.Given())
				needs, wait = false, lookAgain
			default:
				h.w.log().Warn("schedules: the credential of a run was not renewed; it is tried again", "run", h.f.RunID, "code", fl.Code, "status", fl.Status, "given", fl.Given(), "cause", transport.Cause(fl.Cause))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-h.w.after(wait):
		}
	}
}

// giveUp cancels a run that may not go on, with the last credential there was.
func (h *hand) giveUp(ctx context.Context, reason string) {
	h.mu.Lock()
	h.reason = reason
	h.mu.Unlock()
	h.w.log().Info("schedules: a run may not go on; it is cancelled", "run", h.f.RunID, "code", reason)
	for {
		who := h.member()
		if who.Token == "" {
			who, _ = h.w.Grants.Token(ctx, h.f.Tenant, h.f.Subject)
		}
		if who.Token != "" {
			fl := h.w.Dispatch.CancelRun(ctx, who, h.f.RunID)
			if fl == nil || fl.Status == http.StatusNotFound || fl.Status == http.StatusConflict {
				return
			}
			h.w.log().Warn("schedules: a run that may not go on could not be cancelled; it is tried again", "run", h.f.RunID, "code", fl.Code, "status", fl.Status, "cause", transport.Cause(fl.Cause))
		}
		select {
		case <-ctx.Done():
			return
		case <-h.w.after(topUpAgain):
		}
	}
}
