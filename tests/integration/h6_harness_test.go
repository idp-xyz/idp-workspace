package integration

// The H6 harness: the workspace in process with the erasure worker, an eraser login on its own pool, a fake idp-host that records
// the deletion calls, and an in-memory object store. Tests start the worker and stop it again (a restart) as they need.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/identity"
	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/api"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/erase"
	"idp-workspace/internal/observability"
	"idp-workspace/internal/runs"
)

const (
	h6Subject = "zed-4817"
	h6Secret  = "SECRET-PHRASE-ZULU-9981"
	h6Master  = "h6-erasure-master-key-of-32-bytes!!"
)

// memBlobs is an object store in memory; failDelete makes Delete fail (a store that is down).
type memBlobs struct {
	mu         sync.Mutex
	objs       map[string][]byte
	failDelete bool
	locked     map[string]bool // objects the store refuses to delete (an object lock)
	tries      map[string]int  // delete attempts per key
}

func (m *memBlobs) lock(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked == nil {
		m.locked = map[string]bool{}
	}
	m.locked[key] = true
}

func (m *memBlobs) unlock(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.locked, key)
}

func (m *memBlobs) attempts(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tries[key]
}

func (m *memBlobs) Put(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = append([]byte(nil), data...)
	return nil
}

func (m *memBlobs) Get(_ context.Context, key string, _ int64) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.objs[key]; ok {
		return b, nil
	}
	return nil, fmt.Errorf("no object %s", key)
}

func (m *memBlobs) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tries == nil {
		m.tries = map[string]int{}
	}
	m.tries[key]++
	if m.failDelete {
		return fmt.Errorf("the object store is down")
	}
	if m.locked[key] {
		return fmt.Errorf("object locked")
	}
	delete(m.objs, key)
	return nil
}

func (m *memBlobs) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.objs)
}

// h6Host is a fake idp-host: runs start in threads, the event stream of a run is held until released, and DELETE /v1/threads/{id} answers
// what the test scripts.
type h6Host struct {
	srv *httptest.Server
	mu  sync.Mutex

	runThread   map[string]string
	runMessage  map[string]string
	deleted     map[string]bool
	dels        []h6Del
	deleteReply func(n int, d h6Del) int // the status of the n-th DELETE call (1-based); nil = 204
	hold        chan struct{}            // when set, event streams wait for it to close
	streamsDone int
	nextThread  int
	postStatus  int // when set, a run is refused with this status
	// extra, when set, gives the AG-UI events (SSE data lines, each ending in a blank line) a run's stream holds before its answer
	extra    func(run string, files []string) string
	attached map[string][]string                   // the refs of the attachments each run was created with
	options  map[string]map[string]json.RawMessage // the idp.host/ options each run was created with
}

type h6Del struct{ Thread, Auth string }

func newH6Host(t *testing.T) *h6Host {
	h := &h6Host{runThread: map[string]string{}, runMessage: map[string]string{}, deleted: map[string]bool{}}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *h6Host) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/agents/"):
		var body struct {
			RunID    string `json:"runId"`
			ThreadID string `json:"threadId"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			Props struct {
				Attachments []struct {
					Ref string `json:"ref"`
				} `json:"idp.host/attachments"`
			} `json:"forwardedProps"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		var all struct {
			Props map[string]json.RawMessage `json:"forwardedProps"`
		}
		_ = json.Unmarshal(raw, &all)
		h.mu.Lock()
		if h.postStatus != 0 {
			st := h.postStatus
			h.mu.Unlock()
			w.WriteHeader(st)
			return
		}
		thread := body.ThreadID
		if thread == "" {
			h.nextThread++
			thread = fmt.Sprintf("thr_h6_%d", h.nextThread)
		}
		if h.deleted[thread] {
			h.mu.Unlock()
			w.WriteHeader(http.StatusGone)
			return
		}
		h.runThread[body.RunID] = thread
		if h.attached == nil {
			h.attached, h.options = map[string][]string{}, map[string]map[string]json.RawMessage{}
		}
		h.options[body.RunID] = all.Props
		for _, a := range body.Props.Attachments {
			h.attached[body.RunID] = append(h.attached[body.RunID], a.Ref)
		}
		if len(body.Messages) > 0 {
			h.runMessage[body.RunID] = body.Messages[0].Content
		}
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprintf(w, `{"runId":%q,"threadId":%q,"status":"QUEUED"}`, body.RunID, thread)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/events"):
		run := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/runs/"), "/events")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"type\":\"RUN_STARTED\"}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		h.mu.Lock()
		hold := h.hold
		h.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		h.mu.Lock()
		thread, msg := h.runThread[run], h.runMessage[run]
		gone := h.deleted[thread]
		h.streamsDone++
		h.mu.Unlock()
		if gone {
			_, _ = io.WriteString(w, "data: {\"type\":\"RUN_ERROR\",\"code\":\"ERASED\",\"message\":\"the conversation was deleted\"}\n\n")
			return
		}
		h.mu.Lock()
		extra, files := h.extra, h.attached[run]
		h.mu.Unlock()
		if extra != nil {
			_, _ = io.WriteString(w, extra(run, files))
		}
		text, _ := json.Marshal("You said: " + msg)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"TEXT_MESSAGE_START\",\"messageId\":\"m1\"}\n\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":%s}\n\ndata: {\"type\":\"TEXT_MESSAGE_END\",\"messageId\":\"m1\"}\n\ndata: {\"type\":\"RUN_FINISHED\"}\n\n", text)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/threads/") && strings.HasSuffix(path, "/runs"):
		thread := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/threads/"), "/runs")
		h.mu.Lock()
		var runs []string
		for run, th := range h.runThread {
			if th == thread {
				runs = append(runs, fmt.Sprintf(`{"runId":%q,"threadId":%q,"status":"COMPLETED","createdAt":"2026-12-10T08:00:00Z"}`, run, thread))
			}
		}
		h.mu.Unlock()
		sort.Strings(runs)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"runs":[%s]}`, strings.Join(runs, ","))
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/v1/threads/"):
		d := h6Del{Thread: strings.TrimPrefix(path, "/v1/threads/"), Auth: r.Header.Get("Authorization")}
		h.mu.Lock()
		h.dels = append(h.dels, d)
		n := len(h.dels)
		reply := h.deleteReply
		h.mu.Unlock()
		status := http.StatusNoContent
		if reply != nil {
			status = reply(n, d)
		}
		if status >= 200 && status < 300 {
			h.mu.Lock()
			h.deleted[d.Thread] = true
			h.mu.Unlock()
		}
		w.WriteHeader(status)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/answer"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (h *h6Host) delCalls() []h6Del {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]h6Del(nil), h.dels...)
}

func (h *h6Host) streams() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.streamsDone
}

type h6 struct {
	*env
	host        *h6Host
	blobs       *memBlobs
	keys        *postgres.Keys
	eraserURL   string
	a           *api.API
	er          *postgres.Eraser
	worker      *erase.Worker
	cancel      context.CancelFunc
	done        chan struct{}
	runs        map[string]string // thread -> its last run id
	personTypes []string          // nil = the default list
	backoff     time.Duration     // the retry delay of a failed erasure; 0 = 20ms
}

// newH6 builds the environment. The worker is not running until startWorker is called.
func newH6(t *testing.T) *h6 {
	t.Helper()
	e := newEnv(t)
	ctx := context.Background()
	if err := postgres.EnsureEraserLogin(ctx, e.ownerURL, "idp_ws_it_eraser", "it-eraser-password"); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(e.ownerURL)
	u.User = url.UserPassword("idp_ws_it_eraser", "it-eraser-password")
	keys, err := postgres.NewKeys([]byte(h6Master))
	if err != nil {
		t.Fatal(err)
	}
	e.store.Keys = keys
	h := &h6{env: e, host: newH6Host(t), blobs: &memBlobs{objs: map[string][]byte{}}, keys: keys, eraserURL: u.String(), runs: map[string]string{}}
	e.store.Blobs = h.blobs
	for name, spec := range map[string]struct {
		tenant string
		roles  []string
	}{
		h6Subject: {e.tenantA, []string{authorization.RoleMember}},
		"era1":    {e.tenantA, []string{authorization.RoleEraser}},
		"era2":    {e.tenantA, []string{authorization.RoleEraser}},
		"erb":     {e.tenantB, []string{authorization.RoleEraser}},
		"erb2":    {e.tenantB, []string{authorization.RoleEraser}},
	} {
		tok, err := identity.DevToken([]byte(devSecret), profile, name, spec.tenant, spec.roles, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		e.tokens[name] = tok
	}
	verifier, _ := identity.NewDevVerifier(profile, []byte(devSecret))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := &dispatch.Dispatcher{Host: &dispatch.Downstream{Endpoint: h.host.srv.URL, Auth: dispatch.AuthForward}, WebhookSecret: e.secret, EERTenant: "eer-acme",
		EER: &dispatch.Downstream{Endpoint: e.eer.srv.URL, Auth: dispatch.AuthStatic, Token: func() (string, error) { return "t", nil }}}
	d.Tickets = e.tickets
	h.a = &api.API{Store: e.store, Auth: verifier, Dispatcher: d, Log: log, Metrics: observability.NewMetrics(), Version: "it", DevMode: true,
		Files: api.FileConfig{MaxBytes: 1 << 20, QuotaBytes: 3 << 20, QuotaFiles: 6, Retention: time.Hour, RunFiles: 2},
		Runs:  &runs.Follower{Store: e.store, Endpoint: h.host.srv.URL, Log: log, Tickets: e.store, TicketTTL: time.Hour, Files: e.store, MarkRetry: 20 * time.Millisecond}}
	srv := httptest.NewServer(h.a.Handler())
	t.Cleanup(srv.Close)
	e.api = srv
	e.hook.replies = func(r recorded) (int, string) {
		return 200, fmt.Sprintf(`{"accepted":true,"echo":%q}`, fmt.Sprint(r.Body["input"]))
	}
	t.Cleanup(h.stopWorker)
	return h
}

// withSchedules has the service answer the routes of the schedules, with nothing that could ask an identity provider.
func (h *h6) withSchedules() {
	h.t.Helper()
	h.a.Schedules = &api.Schedules{Limits: postgres.DefaultScheduleLimits}
	srv := httptest.NewServer(h.a.Handler())
	h.t.Cleanup(srv.Close)
	h.api = srv
}

// openEraser opens the eraser pool and makes the worker, without running it (the API can then take deletions that nothing works on yet).
func (h *h6) openEraser() {
	h.t.Helper()
	if h.er != nil {
		return
	}
	er, err := postgres.OpenEraser(context.Background(), h.eraserURL, h.keys)
	if err != nil {
		h.t.Fatal(err)
	}
	er.Blobs = h.blobs
	er.PersonTypes = h.personTypes
	backoff := h.backoff
	if backoff == 0 {
		backoff = 20 * time.Millisecond
	}
	er.ErasureBackoff = func(int) time.Duration { return backoff }
	h.er = er
	h.worker = &erase.Worker{Eraser: er, Host: h.a.Dispatcher.Host, Interval: 40 * time.Millisecond, Backoff: func(int) time.Duration { return 80 * time.Millisecond }}
	h.a.Erase = h.worker
}

// startWorker runs the worker; it can be called again after stopWorker (a restart of the service).
func (h *h6) startWorker() {
	h.t.Helper()
	h.openEraser()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan struct{})
	go func() { defer close(h.done); h.worker.Run(ctx) }()
}

func (h *h6) stopWorker() {
	if h.cancel != nil {
		h.cancel()
		<-h.done
		h.cancel = nil
	}
	if h.er != nil {
		h.er.Close()
		h.er = nil
		// a service that stops in the middle of a job leaves its lease, which expires after two minutes; the test does not wait for that
		h.exec(`UPDATE thread_deletions SET lease_until = NULL`)
	}
}

// eventually polls until fn is true.
func eventually(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// sql runs a statement as the schema owner (a superuser: row-level security does not apply) and returns the first column of every row as text.
func (h *h6) sql(q string, args ...any) []string {
	h.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, h.ownerURL)
	if err != nil {
		h.t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, q, args...)
	if err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, fmt.Sprint(v))
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *h6) exec(q string, args ...any) {
	h.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, h.ownerURL)
	if err != nil {
		h.t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, q, args...); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

func (h *h6) count(q string, args ...any) int {
	h.t.Helper()
	rows := h.sql(q, args...)
	var n int
	_, _ = fmt.Sscan(rows[0], &n)
	return n
}

// setup creates the workspace us-ops with bob, carol and zed as members and the orders app installed.
func (h *h6) setup() {
	h.t.Helper()
	e := h.env
	e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US operations"})
	for _, m := range []string{"bob", "carol", h6Subject} {
		e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/"+m, "alice", map[string]any{"roles": []string{}})
	}
	manifest := strings.Replace(ordersManifest, "WEBHOOK", e.hook.srv.URL+"/hooks/hold", 1)
	e.must(201, "POST", "/api/v1/apps", "alice", manifest)
	e.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", map[string]any{"version": "1.2.0", "config": map[string]any{"region": "us"}})
}

// ask starts (or continues, with thread) a conversation as who; it returns the thread and the run.
func (h *h6) ask(who, thread, message string) (string, string) {
	h.t.Helper()
	body := map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": message}}
	if thread != "" {
		body["threadId"] = thread
	}
	out := h.env.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", who, body)
	res := out["result"].(map[string]any)
	th, run := res["threadId"].(string), res["id"].(string)
	h.runs[th] = run
	return th, run
}

// conversations lists the threads who sees.
func (h *h6) conversations(who string) []string {
	h.t.Helper()
	out := h.env.must(200, "GET", "/v1/workspaces/us-ops/conversations", who, nil)
	var ids []string
	for _, c := range out["conversations"].([]any) {
		ids = append(ids, c.(map[string]any)["threadId"].(string))
	}
	return ids
}

// inboxFor lists the items (any status) who sees in us-ops.
func (h *h6) inboxFor(who string) []map[string]any {
	h.t.Helper()
	var out []map[string]any
	for _, it := range h.env.must(200, "GET", "/v1/workspaces/us-ops/inbox?status=all&archived=true", who, nil)["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

// deletionState is the status the job reports to the member; "" when there is no job.
func (h *h6) deletionState(who, thread string) string {
	h.t.Helper()
	st, out := h.env.call("GET", "/v1/workspaces/us-ops/conversations/"+thread+"/deletion", who, nil)
	if st == 404 {
		return ""
	}
	if st != 200 {
		h.t.Fatalf("deletion status %d %v", st, out)
	}
	return fmt.Sprint(out["status"])
}

func (h *h6) waitDeleted(who, thread string) {
	h.t.Helper()
	eventually(h.t, "the deletion of "+thread, func() bool { return h.deletionState(who, thread) == "done" })
}
