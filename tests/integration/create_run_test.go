package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"idp-workspace/internal/dispatch"
)

// unsure puts a host in front of the fake one that makes the run or not (made) and does not say so: it hangs (status 0) or answers status.
func (h *h6) unsure(made bool, status int) (questions *atomic.Int32) {
	h.t.Helper()
	questions = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/agents/"):
			if made {
				h.host.serve(httptest.NewRecorder(), r)
			} else {
				_ = json.NewDecoder(r.Body).Decode(&struct{}{})
			}
			if status == 0 {
				<-r.Context().Done()
				return
			}
			w.WriteHeader(status)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/runs/") && !strings.HasSuffix(r.URL.Path, "/events"):
			questions.Add(1)
			run := strings.TrimPrefix(r.URL.Path, "/v1/runs/")
			h.host.mu.Lock()
			thread, ok := h.host.runThread[run]
			h.host.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprintf(w, `{"runId":%q,"threadId":%q,"status":"RUNNING"}`, run, thread)
		default:
			h.host.serve(w, r)
		}
	}))
	h.t.Cleanup(srv.Close)
	h.a.Dispatcher.Host.Endpoint, h.a.Runs.Endpoint = srv.URL, srv.URL
	h.a.Dispatcher.HostCreateTimeout, h.a.Dispatcher.Host.Timeout = time.Second, time.Second
	return questions
}

func review(message string) map[string]any {
	return map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": message}}
}

// recorded is what the workspace kept of bob's one invocation: its status, its run and its item's title.
func (h *h6) recorded() (status, run, title string) {
	h.t.Helper()
	status = strings.Join(h.sql(`SELECT status FROM action_invocations`), ",")
	run = strings.Join(h.sql(`SELECT coalesce(result->>'id', '') FROM action_invocations`), ",")
	title = strings.Join(h.sql(`SELECT title FROM inbox_items`), ",")
	return
}

// D88: a run that idp-host made without saying so is the member's all the same: the answer, the record and the item are those of any other run.
func TestARunMadeWithoutAnAnswerIsTheMembers(t *testing.T) {
	for name, status := range map[string]int{"the host does not answer": 0, "the host answers 502": 502} {
		t.Run(name, func(t *testing.T) {
			h := newH6(t)
			h.setup()
			h.unsure(true, status)
			out := h.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", review("where is it"), "Idempotency-Key", "k1")
			res := out["result"].(map[string]any)
			if res["threadId"] != "thr_h6_1" || res["status"] != "RUNNING" {
				t.Errorf("%v", res)
			}
			if again := h.must(200, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", review("where is it"), "Idempotency-Key", "k1"); fmt.Sprint(again["result"]) != fmt.Sprint(res) {
				t.Errorf("replayed %v", again)
			}
			eventually(t, "the item of the finished run", func() bool {
				st, run, title := h.recorded()
				return st == "succeeded" && run == res["id"] && strings.HasSuffix(title, " — finished")
			})
		})
	}
	t.Run("a run the host did not make stays a failure", func(t *testing.T) {
		h := newH6(t)
		h.setup()
		asked := h.unsure(false, 0)
		out := h.must(502, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", review("where is it"))
		if code(out) != "TARGET_UNAVAILABLE" || asked.Load() != 2 {
			t.Errorf("%v, asked %d times", out, asked.Load())
		}
		if st, run, title := h.recorded(); st != "failed" || run != "" || title != "" {
			t.Errorf("%q %q %q", st, run, title)
		}
	})
}

// invokeUntil calls the API as bob with a request that leave cancels, as a browser that goes away does.
func (h *h6) invokeUntil(leave func(cancel context.CancelFunc)) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leave(cancel)
	b, _ := json.Marshal(review("where is it"))
	r := httptest.NewRequest("POST", "/v1/workspaces/us-ops/actions/invoke", strings.NewReader(string(b))).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+h.tokens["bob"])
	r.Header.Set("Content-Type", "application/json")
	h.a.Handler().ServeHTTP(httptest.NewRecorder(), r)
	if ctx.Err() == nil {
		h.t.Fatal("setup: the browser never left")
	}
}

// D89: what follows a run that was started - its item, its follower, its record - does not depend on the page still being there.
func TestABrowserThatLeavesDoesNotLoseARunThatWasStarted(t *testing.T) {
	kept := func(h *h6) {
		h.t.Helper()
		if st, run, title := h.recorded(); st != "succeeded" || !strings.HasPrefix(run, "ws_") || title == "" {
			h.t.Errorf("kept: status %q, run %q, item %q", st, run, title)
		}
		eventually(h.t, "the run to be followed to its end", func() bool { _, _, title := h.recorded(); return strings.HasSuffix(title, " — finished") })
	}
	t.Run("right after the host answered", func(t *testing.T) {
		h := newH6(t)
		h.setup()
		h.invokeUntil(func(cancel context.CancelFunc) {
			d := h.a.Dispatcher.Host
			d.Auth = dispatch.AuthStatic
			var n atomic.Int32
			d.Token = func() (string, error) { // asked for the creation, then for the follower: between the two the browser leaves
				if n.Add(1) == 2 {
					cancel()
				}
				return "svc", nil
			}
		})
		kept(h)
	})
	t.Run("before the host answered, when it had made the run", func(t *testing.T) {
		h := newH6(t)
		h.setup()
		h.unsure(true, 0)
		h.a.Dispatcher.HostCreateTimeout = 20 * time.Second
		h.invokeUntil(func(cancel context.CancelFunc) { time.AfterFunc(400*time.Millisecond, cancel) })
		kept(h)
	})
}
