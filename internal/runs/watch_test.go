package runs

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/schedule/scheduletest"
	"idp-workspace/internal/workspace"
)

// board keeps an item as the store does: what the rule of a write does not allow is not written.
type board struct {
	mu    sync.Mutex
	items []postgres.ItemInput // every version
	fail  error
}

func (b *board) PutItem(_ context.Context, _, _, _ string, in postgres.ItemInput) (*workspace.InboxItem, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return nil, false, b.fail
	}
	if n := len(b.items); n > 0 && in.Allow != nil {
		last := b.items[n-1]
		if !in.Allow(&workspace.InboxItem{Title: last.Title, Summary: last.Summary, DueAt: last.DueAt, Version: n}) {
			return nil, false, nil
		}
	}
	b.items = append(b.items, in)
	return nil, false, nil
}

func (b *board) states() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, in := range b.items {
		_, s := splitTitle(in.Title)
		out = append(out, strings.TrimPrefix(s, " — "))
	}
	return strings.Join(out, " > ")
}

func (b *board) summary() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.items) == 0 {
		return ""
	}
	return b.items[len(b.items)-1].Summary
}

// ticks is a clock that jumps to whatever is waited for, for waits shorter than a minute; longer ones never come.
type ticks struct {
	mu sync.Mutex
	at time.Time
}

func (c *ticks) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *ticks) wait(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d < time.Minute {
		c.at = c.at.Add(d)
		time.AfterFunc(time.Millisecond, func() { ch <- time.Time{} })
	}
	return ch
}

type watching struct {
	t     *testing.T
	host  *scheduletest.Host
	board *board
	clock *ticks
	f     *Follower
	seen  int64
	mu    sync.Mutex
	renew int
}

func newWatching(t *testing.T) *watching {
	w := &watching{t: t, host: scheduletest.NewHost(t), board: &board{}, clock: &ticks{at: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}}
	w.host.Set(func(k *scheduletest.HostKnobs) { k.Now = w.clock.now })
	w.f = &Follower{Endpoint: w.host.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return w
}

// start makes the run on the host and watches it; the channel gives how it ended.
func (w *watching) watch(ctx context.Context, after int64) chan string {
	done := make(chan string, 1)
	go func() {
		end, err := w.f.Watch(ctx, Watched{Run: Run{Tenant: "t", Workspace: "w", Subject: "bob", RunID: "ws_1", Thread: "sch_1", Title: "晨报 · 12月31日 08:00"}, After: after, Items: w.board, Now: w.clock.now, Wait: w.clock.wait,
			Bearer: func(_ context.Context, renew bool) (string, error) {
				w.mu.Lock()
				defer w.mu.Unlock()
				if renew {
					w.renew++
				}
				return "bob", nil
			}, Seen: func(n int64) { w.mu.Lock(); w.seen = n; w.mu.Unlock() }})
		if err != nil {
			end = err.Error()
		}
		done <- end
	}()
	return done
}

func (w *watching) create() {
	w.t.Helper()
	w.host.Make("ws_1", "sch_1", "bob")
}

func (w *watching) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("%s: never; the item: %s", what, w.board.states())
		}
	}
}

func (w *watching) ended(done chan string, want string) {
	w.t.Helper()
	select {
	case got := <-done:
		if got != want {
			w.t.Fatalf("it ended %q, want %q; the item: %s", got, want, w.board.states())
		}
	case <-time.After(5 * time.Second):
		w.t.Fatalf("it never ended; the item: %s", w.board.states())
	}
}

// T15 (D131): a stream that breaks says nothing about the run.
func TestAStreamThatBreaksIsAskedForAgain(t *testing.T) {
	w := newWatching(t)
	w.create()
	done := w.watch(context.Background(), 0)
	for n := range 3 {
		w.until("a stream", func() bool { return w.host.Streaming() == 1 })
		w.host.Emit("ws_1", `{"type":"TEXT_MESSAGE_START"}`, `{"type":"TEXT_MESSAGE_CONTENT","delta":"part"}`, `{"type":"TEXT_MESSAGE_END"}`)
		w.until("the events", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.seen == int64(1+3*(n+1)) })
		w.host.CutStreams()
		w.until("the next one", func() bool { return w.host.Asked("/events") > n+1 })
	}
	if got := w.host.Asked("/events?after=10"); got != 1 {
		t.Errorf("after three breaks the stream is not read on from the last event: %v", w.host.Requests)
	}
	w.host.Finish("ws_1", "The report.")
	w.ended(done, EndCompleted)
	if got := w.board.states(); got != "running > finished" || w.board.summary() != "The report." {
		t.Errorf("the item: %s, %q", got, w.board.summary())
	}
}

func TestAHostThatIsAwayIsWaitedFor(t *testing.T) {
	w := newWatching(t)
	w.create()
	done := w.watch(context.Background(), 0)
	w.until("a stream", func() bool { return w.host.Streaming() == 1 })
	w.host.Set(func(k *scheduletest.HostKnobs) { k.Down = true })
	from := w.clock.now()
	w.until("ten minutes", func() bool { return w.clock.now().Sub(from) > 10*time.Minute })
	if n := w.host.Asked("GET /v1/runs/ws_1"); n > 100 {
		t.Errorf("%d questions in ten minutes: they are not put off", n)
	}
	w.host.Finish("ws_1", "Late, but there.")
	w.host.Set(func(k *scheduletest.HostKnobs) { k.Down = false })
	w.ended(done, EndCompleted)
	if got := w.board.states(); got != "running > finished" {
		t.Errorf("the item: %s", got)
	}

	// past its deadline and the grace, there is nothing more to wait for
	w = newWatching(t)
	w.create()
	done = w.watch(context.Background(), 0)
	w.until("a stream", func() bool { return w.host.Streaming() == 1 })
	from = w.clock.now()
	w.host.Set(func(k *scheduletest.HostKnobs) { k.Down = true })
	w.ended(done, EndLost)
	if waited := w.clock.now().Sub(from); waited < 33*time.Minute || waited > 34*time.Minute {
		t.Errorf("it was given up after %s; the run had 30 minutes and gets 3 more", waited)
	}
	if got := w.board.states(); got != "running > result unavailable" {
		t.Errorf("the item: %s", got)
	}
}

// One who takes over from the middle: what was decided does not come back, what waits is shown, and the end is told whole.
func TestARunIsTakenOverInTheMiddle(t *testing.T) {
	w := newWatching(t)
	w.create()
	w.host.Emit("ws_1", `{"type":"CUSTOM","name":"idp.host/file.delivered","value":{"name":"report.xlsx"}}`)
	w.host.Wait("ws_1", "orders__hold", w.clock.now().Add(time.Hour))
	w.host.Confirm("ws_1")
	ctx, stop := context.WithCancel(context.Background())
	first := w.watch(ctx, 0)
	w.until("a silent stream", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.seen == 5 })
	if got := w.board.states(); got != "running" {
		t.Errorf("a confirmation that was decided is shown again: %s", got)
	}
	stop()
	w.ended(first, context.Canceled.Error())
	if got := w.board.states(); got != "running" {
		t.Errorf("one who stops watching writes: %s", got)
	}

	// it waits again while nobody watches; the next one starts before that
	w.host.Wait("ws_1", "orders__refund", w.clock.now().Add(time.Hour))
	second := w.watch(context.Background(), 2)
	w.until("the waiting", func() bool { return w.board.states() == "running > awaiting confirmation" })
	if !strings.Contains(w.board.summary(), "orders__refund") || strings.Contains(w.board.summary(), "orders__hold") {
		t.Errorf("what waits: %s", w.board.summary())
	}
	w.until("a stream", func() bool { return w.host.Streaming() == 1 })
	w.host.Confirm("ws_1")
	w.until("it goes on", func() bool { return w.board.states() == "running > awaiting confirmation > running" })
	w.host.Finish("ws_1", "Done.")
	w.ended(second, EndCompleted)
	if got := w.board.states(); got != "running > awaiting confirmation > running > finished" || w.board.summary() != "Files delivered: report.xlsx\n\nDone." {
		t.Errorf("the item: %s, %q", got, w.board.summary())
	}
}

func TestHowAWatchedRunEnds(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(h *scheduletest.Host)
		want string
		item string
	}{
		{"it fails", func(h *scheduletest.Host) { h.Fail("ws_1", "MODEL_ERROR") }, EndFailed, "running > failed"},
		{"its owner cancels it", func(h *scheduletest.Host) { h.Cancel("ws_1") }, EndCancelled, "running > failed"},
		{"its conversation is deleted", func(h *scheduletest.Host) { h.Forget("sch_1") }, EndGone, "running > result unavailable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWatching(t)
			w.create()
			done := w.watch(context.Background(), 0)
			w.until("a stream", func() bool { return w.host.Streaming() == 1 })
			c.end(w.host)
			w.ended(done, c.want)
			if got := w.board.states(); got != c.item {
				t.Errorf("the item: %s", got)
			}
		})
	}
}

func TestACredentialThatIsTakenNoMoreIsRenewed(t *testing.T) {
	w := newWatching(t)
	w.create()
	w.host.Set(func(k *scheduletest.HostKnobs) { k.Streams = 401 })
	done := w.watch(context.Background(), 0)
	w.until("a new credential", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.renew > 0 })
	w.host.Set(func(k *scheduletest.HostKnobs) { k.Streams = 0 })
	w.host.Finish("ws_1", "ok")
	w.ended(done, EndCompleted)
}
