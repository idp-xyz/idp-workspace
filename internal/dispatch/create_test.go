package dispatch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-workspace/internal/workspace"
)

// slowHost is an idp-host whose creation takes as long as a test says and may make the run without answering for it.
type slowHost struct {
	srv *httptest.Server

	mu    sync.Mutex
	posts int
	gets  []string // the credential of each question for the run

	delay  time.Duration // before the creation is answered
	status int           // of the creation; 0 = 202
	answer string        // of the creation; "" = the run
	cut    bool          // the creation's connection is cut instead of answered
	misses int           // how many questions for the run are answered 404 before it is there; -1 = it never is
}

func newSlowHost(t *testing.T) *slowHost {
	h := &slowHost{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			h.mu.Lock()
			h.gets = append(h.gets, r.Header.Get("Authorization"))
			miss := h.misses < 0 || len(h.gets) <= h.misses
			h.mu.Unlock()
			if miss || !strings.HasPrefix(r.URL.Path, "/v1/runs/ws_") {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"no such run"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"runId":"`+strings.TrimPrefix(r.URL.Path, "/v1/runs/")+`","threadId":"thr_made","status":"RUNNING"}`)
			return
		}
		h.mu.Lock()
		h.posts++
		h.mu.Unlock()
		select {
		case <-time.After(h.delay):
		case <-r.Context().Done():
			return
		}
		if h.cut {
			panic(http.ErrAbortHandler)
		}
		status, answer := h.status, h.answer
		if status == 0 {
			status = 202
		}
		if answer == "" {
			var in struct {
				RunID string `json:"runId"`
			}
			_ = json.Unmarshal(raw, &in)
			answer = `{"runId":"` + in.RunID + `","threadId":"thr_1","status":"QUEUED"}`
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *slowHost) asked() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.gets) }

func (h *slowHost) dispatcher() *Dispatcher {
	return &Dispatcher{Host: &Downstream{Name: "idp-host", Endpoint: h.srv.URL, Auth: AuthForward, Timeout: 300 * time.Millisecond}, HostCreateTimeout: 2 * time.Second}
}

var hostRunReq = req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "a"}, `{"message":"hi"}`)

const madeRun = "ws_11111111222243338444555555555555"

func TestACreationHasATimeOfItsOwn(t *testing.T) {
	t.Run("an answer later than the other calls may take is a success", func(t *testing.T) {
		h := newSlowHost(t)
		h.delay = time.Second
		res, f := h.dispatcher().Dispatch(context.Background(), hostRunReq)
		if f != nil || !strings.Contains(string(res), `"threadId":"thr_1"`) || h.asked() != 0 {
			t.Fatalf("%s %v, asked %d times", res, f, h.asked())
		}
	})
	t.Run("no answer ends at the creation's own time", func(t *testing.T) {
		h := newSlowHost(t)
		h.delay, h.misses = time.Minute, -1
		d := h.dispatcher()
		start := time.Now()
		_, f := d.Dispatch(context.Background(), hostRunReq)
		if took := time.Since(start); f == nil || f.Code != "TARGET_UNAVAILABLE" || f.Message != "idp-host unreachable" || took < 2*time.Second || took > 5*time.Second {
			t.Fatalf("%v after %s", f, took)
		}
	})
	t.Run("the other calls keep theirs", func(t *testing.T) {
		h := newSlowHost(t)
		h.delay = time.Second
		if _, f := h.dispatcher().Host.Do(context.Background(), hostRunReq.Principal, http.MethodPost, "/v1/runs/x/cancel", "", nil, nil); f == nil {
			t.Fatal("a call that is no creation waited for its answer")
		}
	})
	if DefaultHostCreateTimeout != 30*time.Second || (&Dispatcher{}).createTimeout() != DefaultHostCreateTimeout {
		t.Error("the default is 30 s: above idp-host's 20 s and 5 s, below this server's 60 s")
	}
}

func TestARunTheHostDidMakeIsAdopted(t *testing.T) {
	for name, c := range map[string]struct {
		host  func(h *slowHost)
		asked int
	}{
		"no answer in time":                     {func(h *slowHost) { h.delay = time.Minute }, 1},
		"the connection is lost":                {func(h *slowHost) { h.cut = true }, 1},
		"a 502":                                 {func(h *slowHost) { h.status, h.answer = 502, "bad gateway" }, 1},
		"a success that cannot be read":         {func(h *slowHost) { h.answer = `{"runId":` }, 1},
		"the run is there only a moment later":  {func(h *slowHost) { h.status, h.answer, h.misses = 503, "x", 1 }, 2},
		"the member's browser left in the wait": {func(h *slowHost) { h.delay = time.Minute }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := newSlowHost(t)
			c.host(h)
			d := h.dispatcher()
			d.HostCreateTimeout = 700 * time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if strings.Contains(name, "browser") {
				d.HostCreateTimeout = 10 * time.Second
				time.AfterFunc(300*time.Millisecond, cancel)
			}
			res, f := d.Dispatch(ctx, hostRunReq)
			if f != nil {
				t.Fatal(f)
			}
			var out map[string]any
			_ = json.Unmarshal(res, &out)
			if out["id"] != madeRun || out["threadId"] != "thr_made" || out["status"] != "RUNNING" || out["system"] != "host" || out["kind"] != "run" {
				t.Errorf("%s", res)
			}
			if h.asked() != c.asked || h.gets[0] != "Bearer user-token" || h.posts != 1 {
				t.Errorf("%d creations, asked %v", h.posts, h.gets)
			}
		})
	}
}

func TestWhatIsNotAdopted(t *testing.T) {
	t.Run("a run the host did not make: the failure stands after a second question", func(t *testing.T) {
		h := newSlowHost(t)
		h.status, h.answer, h.misses = 502, `{"error":{"code":"CONTEXT_UNAVAILABLE"}}`, -1
		start := time.Now()
		_, f := h.dispatcher().Dispatch(context.Background(), hostRunReq)
		if f == nil || f.Code != "TARGET_UNAVAILABLE" || f.Message != "idp-host answered 502 CONTEXT_UNAVAILABLE" || h.asked() != 2 || time.Since(start) < 900*time.Millisecond {
			t.Errorf("%v, asked %d times in %s", f, h.asked(), time.Since(start))
		}
	})
	t.Run("a refusal is an answer", func(t *testing.T) {
		h := newSlowHost(t)
		h.status, h.answer = 429, `{"error":{"code":"QUOTA_EXCEEDED"}}`
		if _, f := h.dispatcher().Dispatch(context.Background(), hostRunReq); f == nil || f.Code != "TARGET_REJECTED" || h.asked() != 0 {
			t.Errorf("%v, asked %d times", f, h.asked())
		}
	})
	t.Run("a creation that was never sent", func(t *testing.T) {
		h := newSlowHost(t)
		d := h.dispatcher()
		asked := 0
		d.Host.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				asked++
			}
			return (&http.Transport{}).RoundTrip(r)
		})}
		h.srv.Close()
		start := time.Now()
		if _, f := d.Dispatch(context.Background(), hostRunReq); f == nil || f.Message != "idp-host unreachable" || asked != 0 || time.Since(start) > time.Second {
			t.Errorf("%v, asked %d times in %s", f, asked, time.Since(start))
		}
	})
	t.Run("no credential", func(t *testing.T) {
		h := newSlowHost(t)
		r := hostRunReq
		r.Principal.Token = ""
		if _, f := h.dispatcher().Dispatch(context.Background(), r); f == nil || !strings.HasPrefix(f.Message, "no credential for idp-host") || h.asked() != 0 || h.posts != 0 {
			t.Errorf("%v", f)
		}
	})
	t.Run("a host that does not answer the question either: the whole of it is bounded", func(t *testing.T) {
		stuck := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}))
		defer stuck.Close()
		d := &Dispatcher{Host: &Downstream{Endpoint: stuck.URL}, HostCreateTimeout: 200 * time.Millisecond}
		start := time.Now()
		if _, f := d.Dispatch(context.Background(), hostRunReq); f == nil || time.Since(start) > 7*time.Second {
			t.Errorf("%v after %s", f, time.Since(start))
		}
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// W4: idp-host has one code for a thread that is another agent's and for one whose run has not ended; which it is, is told in a fixed sentence of the
// workspace's, never in the host's own text (D80).
func TestAThreadWhoseRunGoesOnIsToldApart(t *testing.T) {
	for said, want := range map[string]string{
		"a run is still in progress on this thread":                        "idp-host answered 409 CONFLICT: a run is still in progress on this thread",
		"a run is still in progress on this thread, see http://10.0.0.7:1": "idp-host answered 409 CONFLICT",
		"thread is bound to another agent":                                 "idp-host answered 409 CONFLICT",
		"agent has no published release":                                   "idp-host answered 409 CONFLICT",
	} {
		h := newSlowHost(t)
		b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": "CONFLICT", "message": said}})
		h.status, h.answer = 409, string(b)
		if _, f := h.dispatcher().Dispatch(context.Background(), hostRunReq); f == nil || f.Code != "TARGET_REJECTED" || f.Message != want {
			t.Errorf("%q: %v", said, f)
		}
	}
}
