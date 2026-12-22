// Package runstest is a fake idp-host for the tests of the run follower and its recovery: the run's status, its event stream and its pages of
// events, as idp-host serves them (the stream is closed at every RUN_FINISHED and RUN_ERROR, an interruption's too, and stays open and silent when
// there is nothing more; the page is answered at once).
package runstest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Run is a run on the fake host.
type Run struct {
	Status     string
	FinishedAt time.Time
	Events     []string // the payloads; the ids are 1, 2, …
	CutAfter   int      // the stream breaks after this event id
}

// Host is the fake.
type Host struct {
	*httptest.Server
	// Before, if set, sees every request first and may answer it (true).
	Before func(w http.ResponseWriter, r *http.Request) bool

	mu       sync.Mutex
	runs     map[string]Run
	requests []string
	tokens   []string
	quit     chan struct{}
}

// New starts a host; it is closed with the test.
func New(t *testing.T) *Host {
	h := &Host{runs: map[string]Run{}, quit: make(chan struct{})}
	h.Server = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(func() { close(h.quit); h.CloseClientConnections(); h.Close() })
	return h
}

// Set puts a run on the host, or replaces it.
func (h *Host) Set(id string, r Run) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs[id] = r
}

// Answer makes the host answer every request with a status and a body from now on; status 0 ends that.
func (h *Host) Answer(status int, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Before = nil
	if status != 0 {
		h.Before = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return true
		}
	}
}

// Requests are the paths asked for so far ("run_1", "run_1/events?after=3"; a page has " page" at its end) that contain part.
func (h *Host) Requests(part string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(h.requests), func(s string) bool { return !strings.Contains(s, part) })
}

// Tokens are the bearer tokens of the requests, each once.
func (h *Host) Tokens() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.tokens)
}

func (h *Host) serve(w http.ResponseWriter, r *http.Request) {
	stream := strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	path := strings.TrimPrefix(r.URL.Path, "/v1/runs/")
	name := path
	if after := r.URL.Query().Get("after"); after != "" {
		name += "?after=" + after
	}
	if strings.HasSuffix(path, "/events") && !stream {
		name += " page"
	}
	h.mu.Lock()
	h.requests = append(h.requests, name)
	if tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); !slices.Contains(h.tokens, tok) {
		h.tokens = append(h.tokens, tok)
	}
	id, rest, _ := strings.Cut(path, "/")
	run, ok := h.runs[id]
	before := h.Before
	h.mu.Unlock()
	if before != nil && before(w, r) {
		return
	}
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"run not found"}}`))
		return
	}
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	switch {
	case rest == "":
		out := map[string]any{"runId": id, "status": run.Status}
		if !run.FinishedAt.IsZero() {
			out["finishedAt"] = run.FinishedAt
		}
		_ = json.NewEncoder(w).Encode(out)
	case stream:
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for i := after; i < len(run.Events); i++ {
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", i+1, run.Events[i])
			if typ := typeOf(run.Events[i]); i+1 == run.CutAfter || typ == "RUN_FINISHED" || typ == "RUN_ERROR" {
				return
			}
		}
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-h.quit:
		}
	default:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 1000 {
			limit = 500
		}
		events := []map[string]any{}
		for i := after; i < len(run.Events) && len(events) < limit; i++ {
			events = append(events, map[string]any{"id": i + 1, "type": typeOf(run.Events[i]), "event": json.RawMessage(run.Events[i])})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"events": events})
	}
}

func typeOf(event string) string {
	var e struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal([]byte(event), &e)
	return e.Type
}
