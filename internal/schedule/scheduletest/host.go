package scheduletest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Run is a run on the fake idp-host.
type Run struct {
	ID, Thread, Owner, Key, Agent, Message string
	Body                                   string
	Unattended                             bool
	Status                                 string
	Events                                 []string // the payloads; the ids are 1, 2, …
	Deadline                               time.Time
	Finished                               time.Time
	TopUps                                 []time.Time // when its credential was exchanged again
	Expires                                time.Time   // the end of the credential, once it was
}

// Host is an idp-host that keeps its runs: a creation is found again by conversation, owner and key, and refused when the body is another, as the real one
// does; a stream ends at every RUN_FINISHED and RUN_ERROR and is silent while there is nothing more. The bearer tokens are the ones IDP gives
// ("host:<name>:<n>"), or any other text, which is then the owner itself.
type Host struct {
	URL string

	mu       sync.Mutex
	runs     map[string]*Run
	order    []string
	changed  chan struct{} // closed and replaced whenever something happens
	cut      int           // streams of an earlier number break
	streams  int           // open now
	quit     chan struct{}
	Requests []string
	Gone     map[string]bool // conversations that were deleted
	Knobs    HostKnobs
}

// HostKnobs are what a test turns; read and written under Set.
type HostKnobs struct {
	Down bool // no answer to anything: the connection is cut
	// Create, if set, answers a creation instead: the status and the body. 0 goes on as usual.
	Create func(n int) (int, string)
	// Lost: the creation makes the run and its answer never arrives.
	Lost bool
	// Before runs when a creation has arrived, before it is looked at; After when it made a run, before the answer. A test that blocks in them stalls the caller.
	Before func()
	After  func(r Run)
	// Bare: the runs have no credential of the member's.
	Bare bool
	// Streams that are asked for are answered with this status instead.
	Streams  int
	TopUp    func(r Run) (int, string) // instead of the usual answer
	Life     time.Duration             // of a run's credential; 0 = 10 minutes
	Now      func() time.Time
	Quota    int // how many runs of anybody may go on at once; more are 429. 0 = no bound
	Autorun  bool
	Deadline time.Duration // of a run, from its creation; 0 = 30 minutes
}

// NewHost starts one.
func NewHost(t testing.TB) *Host {
	h := &Host{runs: map[string]*Run{}, changed: make(chan struct{}), quit: make(chan struct{}), Gone: map[string]bool{}, Knobs: HostKnobs{Now: time.Now}}
	srv := httptest.NewServer(http.HandlerFunc(h.serve))
	h.URL = srv.URL
	t.Cleanup(func() { close(h.quit); srv.CloseClientConnections(); srv.Close() })
	return h
}

// Set changes the double under its lock.
func (h *Host) Set(f func(k *HostKnobs)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(&h.Knobs)
	h.wake()
}

func (h *Host) wake() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// Runs are the runs in the order they were made.
func (h *Host) Runs() []Run {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Run
	for _, id := range h.order {
		out = append(out, h.copy(h.runs[id]))
	}
	return out
}

func (h *Host) copy(r *Run) Run {
	c := *r
	c.Events, c.TopUps = append([]string(nil), r.Events...), append([]time.Time(nil), r.TopUps...)
	return c
}

// Asked counts the requests whose line ("POST /v1/…") contains part.
func (h *Host) Asked(part string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.Requests {
		if strings.Contains(r, part) {
			n++
		}
	}
	return n
}

// Make puts a run on the host that goes on, as if its owner had started it.
func (h *Host) Make(id, thread, owner string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	wait := h.Knobs.Deadline
	if wait == 0 {
		wait = 30 * time.Minute
	}
	h.runs[id] = &Run{ID: id, Thread: thread, Owner: owner, Status: "RUNNING", Unattended: true, Deadline: h.Knobs.Now().Add(wait)}
	h.order = append(h.order, id)
	h.emit(h.runs[id], `{"type":"RUN_STARTED"}`)
}

// Forget deletes a conversation with its runs.
func (h *Host) Forget(thread string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Gone[thread] = true
	h.wake()
}

// Streaming is how many streams are open.
func (h *Host) Streaming() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.streams
}

// CutStreams breaks every stream that is open.
func (h *Host) CutStreams() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cut++
	h.wake()
}

// Emit adds events to a run.
func (h *Host) Emit(id string, events ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.emit(h.runs[id], events...)
}

func (h *Host) emit(r *Run, events ...string) {
	r.Events = append(r.Events, events...)
	h.wake()
}

func text(s string) []string {
	d, _ := json.Marshal(s)
	return []string{`{"type":"TEXT_MESSAGE_START","messageId":"m"}`, `{"type":"TEXT_MESSAGE_CONTENT","messageId":"m","delta":` + string(d) + `}`, `{"type":"TEXT_MESSAGE_END","messageId":"m"}`}
}

// Finish ends a run with an answer.
func (h *Host) Finish(id, answer string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.end(h.runs[id], "COMPLETED", append(text(answer), `{"type":"RUN_FINISHED"}`)...)
}

// Fail ends a run with an error.
func (h *Host) Fail(id, code string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.end(h.runs[id], "FAILED", `{"type":"RUN_ERROR","code":"`+code+`","message":"it broke"}`)
}

// Cancel ends a run as its owner does.
func (h *Host) Cancel(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.end(h.runs[id], "CANCELED", `{"type":"RUN_ERROR","code":"CANCELED","message":"canceled by the owner"}`)
}

func (h *Host) end(r *Run, status string, events ...string) {
	if ended(r.Status) {
		return
	}
	r.Status, r.Finished = status, h.Knobs.Now()
	h.emit(r, events...)
}

func ended(status string) bool {
	return status == "COMPLETED" || status == "FAILED" || status == "CANCELED"
}

// Wait makes a run wait for its owner's confirmation of a tool call.
func (h *Host) Wait(id, tool string, until time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.runs[id]
	r.Status = "AWAITING_INPUT"
	h.emit(r, fmt.Sprintf(`{"type":"RUN_FINISHED","outcome":{"type":"interrupt","interrupts":[{"type":"confirmation","toolCallId":"c1","tool":%q,"expiresAt":%q}]}}`, tool, until.UTC().Format(time.RFC3339)))
}

// Confirm is the owner's decision; the run goes on.
func (h *Host) Confirm(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.runs[id]
	r.Status = "RUNNING"
	h.emit(r, `{"type":"CUSTOM","name":"idp.host/confirmation.decided","value":{}}`, `{"type":"RUN_STARTED"}`)
}

func (h *Host) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.Requests = append(h.Requests, r.Method+" "+r.URL.RequestURI())
	down := h.Knobs.Down
	h.mu.Unlock()
	if down {
		panic(http.ErrAbortHandler)
	}
	owner := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if parts := strings.Split(owner, ":"); len(parts) == 3 && parts[0] == "host" {
		owner = parts[1]
	}
	path := r.URL.Path
	switch {
	case r.Method == "POST" && strings.HasPrefix(path, "/v1/agents/"):
		h.create(w, r, owner, string(raw))
	case strings.HasPrefix(path, "/v1/runs/"):
		id, rest, _ := strings.Cut(strings.TrimPrefix(path, "/v1/runs/"), "/")
		h.mu.Lock()
		run := h.runs[id]
		if run == nil || run.Owner != owner || h.Gone[run.Thread] {
			h.mu.Unlock()
			answer(w, 404, `{"error":{"code":"NOT_FOUND","message":"run not found"}}`)
			return
		}
		h.of(w, r, run, rest, raw)
	case r.Method == "DELETE" && strings.HasPrefix(path, "/v1/threads/"):
		h.mu.Lock()
		h.Gone[strings.TrimPrefix(path, "/v1/threads/")] = true
		h.wake()
		h.mu.Unlock()
		w.WriteHeader(204)
	default:
		answer(w, 404, `{"error":{"code":"NOT_FOUND","message":"no route"}}`)
	}
}

func answer(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (h *Host) create(w http.ResponseWriter, r *http.Request, owner, raw string) {
	var in struct {
		RunID    string `json:"runId"`
		ThreadID string `json:"threadId"`
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
		Props map[string]json.RawMessage `json:"forwardedProps"`
	}
	_ = json.Unmarshal([]byte(raw), &in)
	key := r.Header.Get("Idempotency-Key")
	h.mu.Lock()
	before := h.Knobs.Before
	h.mu.Unlock()
	if before != nil {
		before()
	}
	h.mu.Lock()
	k := h.Knobs
	n := 0
	for _, q := range h.Requests {
		if strings.HasPrefix(q, "POST /v1/agents/") {
			n++
		}
	}
	if k.Create != nil {
		if status, body := k.Create(n); status != 0 {
			h.mu.Unlock()
			answer(w, status, body)
			return
		}
	}
	for _, old := range h.runs {
		if in.ThreadID == "" || old.Thread != in.ThreadID || old.Owner != owner {
			continue
		}
		again := old.Key == key && old.Body == raw
		c := h.copy(old)
		h.mu.Unlock()
		if again {
			answer(w, 200, fmt.Sprintf(`{"runId":%q,"threadId":%q,"status":%q}`, c.ID, c.Thread, c.Status))
			return
		}
		answer(w, 409, `{"error":{"code":"CONFLICT","message":"Idempotency-Key was used for a different request"}}`)
		return
	}
	going := 0
	for _, old := range h.runs {
		if !ended(old.Status) {
			going++
		}
	}
	if k.Quota > 0 && going >= k.Quota {
		h.mu.Unlock()
		answer(w, 429, `{"error":{"code":"QUOTA_EXCEEDED","message":"too many runs"}}`)
		return
	}
	run := &Run{ID: in.RunID, Thread: in.ThreadID, Owner: owner, Key: key, Agent: strings.Split(r.URL.Path, "/")[3], Body: raw, Status: "RUNNING", Unattended: string(in.Props["idp.host/unattended"]) == "true"}
	if run.Thread == "" {
		run.Thread = fmt.Sprintf("thr_%d", len(h.order)+1)
	}
	if len(in.Messages) > 0 {
		run.Message = in.Messages[0].Content
	}
	wait := k.Deadline
	if wait == 0 {
		wait = 30 * time.Minute
	}
	run.Deadline = k.Now().Add(wait)
	h.runs[run.ID] = run
	h.order = append(h.order, run.ID)
	h.emit(run, `{"type":"RUN_STARTED"}`)
	if k.Autorun {
		h.end(run, "COMPLETED", append(text("You said: "+run.Message), `{"type":"RUN_FINISHED"}`)...)
	}
	c := h.copy(run)
	h.mu.Unlock()
	if k.After != nil {
		k.After(c)
	}
	if k.Lost {
		panic(http.ErrAbortHandler)
	}
	answer(w, 202, fmt.Sprintf(`{"runId":%q,"threadId":%q,"status":"QUEUED"}`, c.ID, c.Thread))
}

// of answers a request about a run; h is locked, and unlocked here.
func (h *Host) of(w http.ResponseWriter, r *http.Request, run *Run, rest string, raw []byte) {
	k := h.Knobs
	switch {
	case rest == "" && r.Method == "GET":
		out := map[string]any{"runId": run.ID, "threadId": run.Thread, "status": run.Status, "deadlineAt": run.Deadline}
		if !run.Finished.IsZero() {
			out["finishedAt"] = run.Finished
		}
		h.mu.Unlock()
		body, _ := json.Marshal(out)
		answer(w, 200, string(body))
	case rest == "cancel":
		h.end(run, "CANCELED", `{"type":"RUN_ERROR","code":"CANCELED","message":"canceled by the owner"}`)
		h.mu.Unlock()
		answer(w, 200, `{}`)
	case rest == "credential" && (len(raw) > 0 || r.Header.Get("Idempotency-Key") != ""):
		h.mu.Unlock()
		answer(w, 422, `{"error":{"code":"INVALID","message":"no body, no key"}}`)
	case rest == "credential":
		if k.TopUp != nil {
			c := h.copy(run)
			h.mu.Unlock()
			if status, body := k.TopUp(c); status != 0 {
				answer(w, status, body)
				return
			}
			h.mu.Lock()
		}
		if ended(run.Status) {
			h.mu.Unlock()
			answer(w, 409, `{"error":{"code":"RUN_ENDED","message":"the run has ended"}}`)
			return
		}
		if !run.Unattended {
			h.mu.Unlock()
			answer(w, 409, `{"error":{"code":"CONFLICT","message":"the run was not created with idp.host/unattended"}}`)
			return
		}
		if k.Bare {
			h.mu.Unlock()
			answer(w, 200, `{"expiresAt":null}`)
			return
		}
		life := k.Life
		if life == 0 {
			life = 10 * time.Minute
		}
		now := k.Now()
		if n := len(run.TopUps); n == 0 || now.Sub(run.TopUps[n-1]) >= 30*time.Second { // else what it has is the answer, and nothing is exchanged
			run.TopUps = append(run.TopUps, now)
			run.Expires = now.Add(life).UTC().Truncate(time.Second)
		}
		expires := run.Expires
		h.mu.Unlock()
		answer(w, 200, fmt.Sprintf(`{"expiresAt":%q}`, expires.Format(time.RFC3339)))
	case rest == "events" && strings.Contains(r.Header.Get("Accept"), "text/event-stream"):
		h.stream(w, r, run, k)
	case rest == "events":
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		events := []map[string]any{}
		for i := after; i < len(run.Events); i++ {
			events = append(events, map[string]any{"id": i + 1, "type": typeOf(run.Events[i]), "event": json.RawMessage(run.Events[i])})
		}
		h.mu.Unlock()
		body, _ := json.Marshal(map[string]any{"events": events})
		answer(w, 200, string(body))
	default:
		h.mu.Unlock()
		answer(w, 404, `{}`)
	}
}

func (h *Host) stream(w http.ResponseWriter, r *http.Request, run *Run, k HostKnobs) {
	if k.Streams != 0 {
		h.mu.Unlock()
		answer(w, k.Streams, `{}`)
		return
	}
	at, _ := strconv.Atoi(r.URL.Query().Get("after"))
	cut := h.cut
	h.streams++
	defer func() { h.mu.Lock(); h.streams--; h.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	for {
		events, changed, broken := append([]string(nil), run.Events[min(at, len(run.Events)):]...), h.changed, h.cut != cut || h.Knobs.Down || h.Gone[run.Thread]
		h.mu.Unlock()
		if broken {
			panic(http.ErrAbortHandler)
		}
		for _, e := range events {
			at++
			_, _ = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", at, e)
			if t := typeOf(e); t == "RUN_FINISHED" || t == "RUN_ERROR" {
				return
			}
		}
		w.(http.Flusher).Flush()
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		case <-h.quit:
			return
		}
		h.mu.Lock()
	}
}

func typeOf(event string) string {
	var e struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal([]byte(event), &e)
	return e.Type
}
