package runs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// How a run that was watched ended.
const (
	EndCompleted = "completed"
	EndFailed    = "failed"
	EndCancelled = "cancelled"
	EndGone      = "gone" // idp-host has it no more: its conversation was deleted
	EndLost      = "lost" // it was past its deadline and idp-host did not say how it ended
)

// Watched is a run that is followed with nobody there (ADR-0001 D131).
type Watched struct {
	Run       // the token is not used: see Bearer
	After     int64
	Items     Items // what the item is written with: under the lease of the one who watches
	Now       func() time.Time
	Wait      func(d time.Duration) <-chan time.Time
	Bearer    func(ctx context.Context, renew bool) (string, error) // the credential to read with; renew: idp-host took the last one no more
	Seen      func(event int64)                                     // the last event that was read
	StreamFor time.Duration                                         // how long one stream is read before a new one is asked for; 0 = 5 minutes
}

const (
	watchRetry    = time.Second // after a stream that broke, doubling to
	watchRetryMax = 15 * time.Second
	watchBlind    = 30 * time.Minute // how long to go on when the run's deadline was never read
)

// state is what idp-host says of a run.
type hostState struct {
	status   string
	deadline time.Time
}

// Watch follows a run to its end and keeps its item. It differs from Follow in what a broken stream means: nothing. It asks again, from the last event
// it has read, until the run's deadline and a grace have passed, and the item says "running" as long as idp-host has not said anything else. What the
// item says comes from the run's state and not from the events that went by, so one who takes over in the middle does not bring back a confirmation that
// was decided long ago, and the end is read whole, from the first event, whoever has read the beginning. An error is ctx's: somebody else goes on.
func (f *Follower) Watch(ctx context.Context, w Watched) (string, error) {
	own := &Follower{Store: w.Items, Tickets: f.Tickets, TicketTTL: f.TicketTTL, Endpoint: f.Endpoint, HTTP: f.HTTP, Log: f.Log, MaxWait: f.MaxWait}
	wait := f.MaxWait
	if wait == 0 {
		wait = 10 * time.Minute
	}
	limit := w.StreamFor
	if limit == 0 {
		limit = 5 * time.Minute
	}
	r, after, renew, pause := w.Run, w.After, false, watchRetry
	deadline := w.Now().Add(watchBlind)
	var trouble error
	// again waits a while after something that did not work; false when there is no time left
	again := func(err error) (bool, error) {
		var he *hostError
		renew = errors.As(err, &he) && he.status == http.StatusUnauthorized
		trouble = err
		if !w.Now().Before(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-w.Wait(pause):
		}
		pause = min(2*pause, watchRetryMax)
		return true, nil
	}
	for ctx.Err() == nil {
		token, err := w.Bearer(ctx, renew)
		var st hostState
		if err == nil {
			r.Token = token
			st, err = own.look(ctx, r)
		}
		var waits []interrupt
		if err == nil {
			if !st.deadline.IsZero() {
				deadline = st.deadline.Add(runDeadlineGrace)
			}
			switch st.status {
			case statusGone:
				own.put(r, stateUnavailable, goneSummary, nil, nil)
				return EndGone, nil
			case "COMPLETED", "FAILED", "CANCELED":
				rctx, cancel := context.WithTimeout(ctx, time.Minute)
				var out outcome
				out, _, _, err = own.replay(rctx, r)
				cancel()
				if err == nil {
					own.finish(r, out, nil)
					switch {
					case st.status == "CANCELED":
						return EndCancelled, nil
					case out.failed:
						return EndFailed, nil
					}
					return EndCompleted, nil
				}
			case "AWAITING_INPUT":
				rctx, cancel := context.WithTimeout(ctx, time.Minute)
				var at int64
				waits, at, err = own.lastInterruption(rctx, r)
				cancel()
				after = max(after, at)
				if waits != nil {
					state, summary, due := awaiting(r, waits)
					own.put(r, state, summary, due, nil)
					if latest := latestExpiry(waits); latest.Add(wait).After(deadline) {
						deadline = latest.Add(wait)
					}
				}
			case "QUEUED", "RUNNING", "AWAITING_SUBAGENT":
				own.put(r, stateRunning, startedSummary(r), nil, nil)
			default:
				err = errors.New("idp-host gave the run a status that is not known")
			}
		}
		if err == nil {
			var out outcome
			before := after
			out, err = own.listen(ctx, w, r, after, waits, min(limit, max(deadline.Sub(w.Now()), time.Second)))
			after = max(after, out.last)
			if after > before {
				pause = watchRetry
			}
			if err == nil { // an end or an interruption: what it is, idp-host's next word says. It is asked at once, but not without end
				if after > before {
					continue
				}
				err = errNoResume
			}
			if errors.Is(err, errStreamTime) && w.Now().Before(deadline) {
				continue
			}
		}
		if ctx.Err() != nil {
			break
		}
		if goOn, cerr := again(err); cerr != nil {
			return "", cerr
		} else if !goOn {
			own.finish(r, outcome{}, trouble)
			return EndLost, nil
		}
	}
	return "", ctx.Err()
}

var errStreamTime = errors.New("the stream was read for long enough")

// listen reads one stream until it ends, breaks or was open for long enough. Once a run that waited goes on, its item says so.
func (f *Follower) listen(ctx context.Context, w Watched, r Run, after int64, waits []interrupt, limit time.Duration) (outcome, error) {
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-w.Wait(limit):
			cancel(errStreamTime)
		case <-sctx.Done():
		}
	}()
	seen := after
	out, err := f.readWith(sctx, r, after, "", nil, nil, func(ev event) bool {
		seen = ev.id
		if waits != nil && goesOn(ev, waits) {
			waits = nil
			f.put(r, stateRunning, startedSummary(r), nil, nil)
		}
		w.Seen(ev.id)
		return false
	})
	out.last = max(out.last, seen)
	if err != nil && context.Cause(sctx) == errStreamTime {
		err = errStreamTime
	}
	return out, err
}

// look reads the run's status and its deadline.
func (f *Follower) look(ctx context.Context, r Run) (st hostState, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := f.get(ctx, r, "", "application/json")
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	var body struct {
		Status     string    `json:"status"`
		DeadlineAt time.Time `json:"deadlineAt"`
		Error      struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	bad := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body)
	switch {
	case resp.StatusCode == http.StatusNotFound && bad == nil && body.Error.Code == "NOT_FOUND":
		return hostState{status: statusGone}, nil
	case resp.StatusCode != http.StatusOK, bad != nil, body.Status == "":
		return st, &hostError{resp.StatusCode}
	}
	return hostState{status: body.Status, deadline: body.DeadlineAt}, nil
}

// Unfollowed writes that nobody could follow the run to its end; when its member is here again the recovery finds out what became of it (D72).
func (f *Follower) Unfollowed(items Items, r Run, why error) {
	own := &Follower{Store: items, Log: f.Log}
	if why == nil {
		why = errors.New("nobody may read it any more")
	}
	own.finish(r, outcome{}, why)
}
