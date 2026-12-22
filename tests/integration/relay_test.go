package integration

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-workspace/internal/api"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
)

// The relay of a run's event stream as it runs in production (ADR-0001 D77): behind the tracing middleware, over real HTTP, to an idp-host whose stream
// stays open. The run's follower reads the same stream with the token of the start; what the page reads here is told from it by a token of its own.
type relay struct {
	*env
	run string
	log *logBuffer
}

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *logBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// newRelay starts a run of bob's and gives him another token, good for ttl; page answers the requests that carry it.
func newRelay(t *testing.T, ttl time.Duration, page http.HandlerFunc) *relay {
	t.Helper()
	e := newEnv(t)
	log := &logBuffer{}
	e.app.Log = slog.New(slog.NewTextHandler(log, nil))
	e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "us-ops", "displayName": "US operations"})
	e.must(200, "PUT", "/api/v1/workspaces/us-ops/members/bob", "alice", map[string]any{"roles": []string{}})
	e.must(201, "POST", "/api/v1/apps", "alice", strings.Replace(ordersManifest, "WEBHOOK", e.hook.srv.URL+"/hooks/hold", 1))
	e.must(201, "PUT", "/api/v1/workspaces/us-ops/installations/orders", "alice", map[string]any{"version": "1.2.0", "config": map[string]any{"region": "us"}})
	out := e.must(201, "POST", "/v1/workspaces/us-ops/actions/invoke", "bob", map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": "hi"}})
	starter := "Bearer " + e.tokens["bob"]
	e.token("bob", ttl, authorization.RoleMember, "page")
	e.host.mu.Lock()
	e.host.stream = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/events") || r.Header.Get("Authorization") == starter {
			return false
		}
		page(w, r)
		return true
	}
	e.host.mu.Unlock()
	return &relay{env: e, run: out["result"].(map[string]any)["id"].(string), log: log}
}

// open asks for the run's events as the page does; the answer's head must be there within a second.
func (r *relay) open() *http.Response {
	r.t.Helper()
	return within(r.t, time.Second, "the answer's head", r.request)
}

func (r *relay) request() *http.Response {
	// the test's context ends before its servers are closed: a check that failed leaves no stream they would wait for
	req, _ := http.NewRequestWithContext(r.t.Context(), "GET", r.api.URL+"/v1/workspaces/us-ops/runs/"+r.run+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+r.tokens["bob"])
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Error(err)
		return &http.Response{Body: http.NoBody}
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		r.t.Errorf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return resp
}

// within runs f and fails the test when it takes longer than d.
func within[T any](t *testing.T, d time.Duration, what string, f func() T) T {
	t.Helper()
	ch := make(chan T, 1)
	go func() { ch <- f() }()
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		t.Fatalf("%s: not within %s", what, d)
		panic("unreachable")
	}
}

func eventOf(rd *bufio.Reader) string {
	var out string
	for !strings.HasSuffix(out, "\n\n") {
		line, err := rd.ReadString('\n')
		out += line
		if err != nil {
			return out + "<" + err.Error() + ">"
		}
	}
	return out
}

// Design 6.1: an event reaches the page when idp-host has written it, though the stream stays open and the event is small.
func TestARunsEventsArriveOneByOneThroughTheMiddleware(t *testing.T) {
	next := make(chan string)
	r := newRelay(t, time.Hour, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		for {
			w.(http.Flusher).Flush()
			select {
			case s := <-next:
				_, _ = io.WriteString(w, s)
			case <-req.Context().Done():
				return
			}
		}
	})
	resp := r.open()
	rd := bufio.NewReader(resp.Body)
	for i, ev := range []string{"id: 1\ndata: {\"type\":\"RUN_STARTED\"}\n\n", "id: 2\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"delta\":\"Hel\"}\n\n", ": keep-alive\n\n", "id: 3\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"delta\":\"lo\"}\n\n"} {
		next <- ev // the next one only after this one was read
		if got := within(t, time.Second, fmt.Sprintf("event %d", i+1), func() string { return eventOf(rd) }); got != ev {
			t.Fatalf("event %d: %q", i+1, got)
		}
	}
}

// N8: the relay ends when the page's token expires, as a stream that is over, and idp-host's stream ends with it.
func TestTheRelayEndsWhenItsTokenExpires(t *testing.T) {
	gone := make(chan time.Time, 1)
	r := newRelay(t, 3*time.Second, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "id: 1\ndata: {\"type\":\"RUN_STARTED\"}\n\n")
		w.(http.Flusher).Flush()
		<-req.Context().Done()
		gone <- time.Now()
	})
	expires := time.Now().Add(3 * time.Second)
	resp := r.open()
	type read struct {
		body string
		err  error
	}
	got := within(t, 6*time.Second, "the end of the relay", func() read { b, err := io.ReadAll(resp.Body); return read{string(b), err} })
	if got.err != nil || got.body != "id: 1\ndata: {\"type\":\"RUN_STARTED\"}\n\n" {
		t.Errorf("the stream is %q, %v", got.body, got.err)
	}
	at := within(t, 2*time.Second, "the end of idp-host's stream", func() time.Time { return <-gone })
	if at.Before(expires.Add(-1500*time.Millisecond)) || at.After(expires.Add(time.Second)) {
		t.Errorf("it ended %v after the expiry", at.Sub(expires))
	}
	if strings.Contains(r.log.String(), "broke off") {
		t.Errorf("the expiry is logged as a failure: %s", r.log.String())
	}
}

// A token the verifier still takes in its leeway opens no stream: the page is told to come back with another, not that idp-host is away.
func TestATokenThatHasRunOutOpensNoRelay(t *testing.T) {
	r := newRelay(t, -5*time.Second, func(w http.ResponseWriter, _ *http.Request) { t.Error("idp-host was asked") })
	if out := r.must(401, "GET", "/v1/workspaces/us-ops/runs/"+r.run+"/events", "bob", nil, "Accept", "text/event-stream"); code(out) != "UNAUTHENTICATED" {
		t.Errorf("%v", out)
	}
}

// N9: a line of any length passes as it is.
func TestTheRelayHasNoLimitOnALine(t *testing.T) {
	long := "id: 1\r\ndata: {\"type\":\"X\",\"v\":\"" + strings.Repeat("字", 5<<20/3) + "\"}\r\n\r\nid: 2\ndata: {\"type\":\"RUN_FINISHED\"}\n\n"
	r := newRelay(t, time.Hour, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, long)
	})
	resp := r.open()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != long {
		t.Fatalf("%d of %d bytes, %v", len(body), len(long), err)
	}
}

// N9: when idp-host's stream breaks off the page has the bytes until then and nothing more, and the log has the run and the kind of failure.
func TestTheRelayPassesWhatCameBeforeABreak(t *testing.T) {
	const sent = "id: 1\ndata: {\"type\":\"RUN_STARTED\"}\n\nid: 2\ndata: {\"type\":\"SECRET-WORD"
	r := newRelay(t, time.Hour, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sent)
		w.(http.Flusher).Flush()
		time.Sleep(50 * time.Millisecond)
		conn, _, _ := http.NewResponseController(w).Hijack()
		conn.Close()
	})
	body, err := io.ReadAll(r.open().Body)
	if err != nil || string(body) != sent {
		t.Errorf("%q, %v", body, err)
	}
	log := r.log.String()
	if !strings.Contains(log, "run="+r.run) || !strings.Contains(log, "broke off") || strings.Contains(log, "SECRET-WORD") || strings.Contains(log, r.host.srv.URL) {
		t.Errorf("the log: %s", log)
	}
}

// Design 6.6: a client that takes nothing does not hold the relay (and idp-host's stream) for good.
func TestAClientThatReadsNothingIsLeft(t *testing.T) {
	old := api.RelayWriteTimeout
	api.RelayWriteTimeout = 500 * time.Millisecond
	gone := make(chan struct{})
	r := newRelay(t, time.Hour, func(w http.ResponseWriter, req *http.Request) {
		defer close(gone)
		w.Header().Set("Content-Type", "text/event-stream")
		block := bytes.Repeat([]byte(": x\n"), 16<<10)
		for req.Context().Err() == nil {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	})
	u, _ := url.Parse(r.api.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); r.api.Close(); api.RelayWriteTimeout = old })
	fmt.Fprintf(conn, "GET /v1/workspaces/us-ops/runs/%s/events HTTP/1.1\r\nHost: x\r\nAccept: text/event-stream\r\nAuthorization: Bearer %s\r\n\r\n", r.run, r.tokens["bob"])
	within(t, 10*time.Second, "the end of idp-host's stream", func() struct{} { return <-gone })
}

// The cause of a relay that cannot start goes to the log; the caller reads one fixed sentence.
func TestARelayThatCannotStartSaysAFixedSentence(t *testing.T) {
	const want = "the workspace could not reach idp-host"
	r := newRelay(t, time.Hour, func(w http.ResponseWriter, _ *http.Request) {})
	get := func() string {
		return fmt.Sprint(r.must(502, "GET", "/v1/workspaces/us-ops/runs/"+r.run+"/events", "bob", nil, "Accept", "text/event-stream")["error"])
	}
	host := r.app.Dispatcher.Host
	r.app.Dispatcher.Host = &dispatch.Downstream{Endpoint: host.Endpoint, Auth: dispatch.AuthStatic, Token: func() (string, error) { return "", errors.New("CAUSE-ONE http://sts.internal") }}
	if got := get(); !strings.Contains(got, want) || strings.Contains(got, "CAUSE-ONE") {
		t.Errorf("no credential: %s", got)
	}
	r.app.Dispatcher.Host = &dispatch.Downstream{Endpoint: "http://bad host.internal", Auth: dispatch.AuthForward}
	if got := get(); !strings.Contains(got, want) || strings.Contains(got, "internal") {
		t.Errorf("a wrong address: %s", got)
	}
	if log := r.log.String(); !strings.Contains(log, "CAUSE-ONE") || !strings.Contains(log, "invalid character") {
		t.Errorf("the log: %s", log)
	}
}
