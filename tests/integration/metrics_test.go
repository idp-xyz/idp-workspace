package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"idp-workspace/internal/api"
)

// D97 to D99: what requests, streams, callers who leave and the targets' answers leave in /metrics, through the real chain and a real PostgreSQL.

func (e *env) metrics() string {
	rec := httptest.NewRecorder()
	e.app.Metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

// series is the value of `name{labels}`, "" when it is not there.
func (e *env) series(name string) string {
	for _, l := range strings.Split(e.metrics(), "\n") {
		if v, ok := strings.CutPrefix(l, name+" "); ok {
			return v
		}
	}
	return ""
}

// becomes waits for a series: a request is counted when its handler has returned, which the client does not see.
func (e *env) becomes(name, want string) {
	e.t.Helper()
	for end := time.Now().Add(5 * time.Second); e.series(name) != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			e.t.Errorf("%s is %q, want %q", name, e.series(name), want)
			for _, l := range strings.Split(e.metrics(), "\n") {
				if strings.HasPrefix(l, "idp_workspace") && !strings.Contains(l, "_bucket") {
					e.t.Log(l)
				}
			}
			return
		}
	}
}

func (e *env) orders() {
	e.t.Helper()
	e.usOps(strings.Replace(ordersManifest, "WEBHOOK", e.hook.srv.URL+"/hooks/hold", 1))
}

var (
	askTheHost = map[string]any{"app": "orders", "action": "order.review", "input": map[string]any{"message": "hi"}}
	askTheEER  = map[string]any{"app": "orders", "action": "approval.approve", "input": map[string]any{"executionId": "execution:7f3a"}}
	askTheHook = map[string]any{"app": "orders", "action": "order.hold", "input": map[string]any{"orderId": "1001", "reason": "address check"}}
)

const invokePath = "/v1/workspaces/us-ops/actions/invoke"

// A member who closes the page is not a failure of the server: what the handler then says (a query or a call that was cancelled: 500 or 502) reaches
// nobody, and is counted as 499.
func TestACallerWhoLeavesIsNotAServerError(t *testing.T) {
	e := newEnv(t)
	e.orders()
	run := e.must(201, "POST", invokePath, "bob", askTheHost)["result"].(map[string]any)["id"].(string)
	arrived := make(chan struct{}, 1)
	hangs := func(path string) func(http.ResponseWriter, *http.Request) bool {
		return func(_ http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, path) {
				return false
			}
			arrived <- struct{}{}
			<-r.Context().Done()
			return true
		}
	}
	for _, rec := range []*recorder{e.host, e.hook} {
		rec.mu.Lock()
		rec.stream = hangs(map[*recorder]string{e.host: "/v1/runs/" + run, e.hook: "/hooks/hold"}[rec])
		rec.mu.Unlock()
	}
	request := func(ctx context.Context, method, path string, body string) *http.Request {
		req, _ := http.NewRequestWithContext(ctx, method, e.api.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+e.tokens["bob"])
		return req
	}
	for _, c := range []struct {
		what, method, path, body, route string
		waits                           bool // for the other system to have the request
		answers                         int  // what the handler says to nobody
	}{
		{"before a query", "GET", "/v1/workspaces", "", "GET /v1/workspaces", false, 500},
		{"while idp-host works", "GET", "/v1/workspaces/us-ops/runs/" + run, "", "GET /v1/workspaces/{ws}/runs/{run}", true, 502},
		{"while an app's backend works", "POST", invokePath, `{"app":"orders","action":"order.hold","input":{"orderId":"1001","reason":"x"}}`, "POST /v1/workspaces/{ws}/actions/invoke", true, 500},
	} {
		ctx, leave := context.WithCancel(t.Context())
		go func() {
			if c.waits {
				<-arrived
			}
			leave()
		}()
		if !c.waits {
			<-ctx.Done()
		}
		rec := httptest.NewRecorder()
		req := request(ctx, c.method, c.path, c.body)
		req.RequestURI = c.path
		e.api.Config.Handler.ServeHTTP(rec, req)
		t.Logf("%s: the handler answered %d", c.what, rec.Code)
		if rec.Code != c.answers {
			t.Errorf("%s: the handler answered %d, want %d", c.what, rec.Code, c.answers)
		}
		e.becomes(fmt.Sprintf(`idp_workspace_http_requests_total{route="%s",status="499"}`, c.route), "1")
		if v := e.series(fmt.Sprintf(`idp_workspace_http_requests_total{route="%s",status="%d"}`, c.route, c.answers)); v != "" {
			t.Errorf("%s: counted as %d", c.what, c.answers)
		}
	}
	// and over the network, where only the connection says that the caller has gone
	ctx, leave := context.WithCancel(t.Context())
	go func() { <-arrived; leave() }()
	if _, err := http.DefaultClient.Do(request(ctx, "GET", "/v1/workspaces/us-ops/runs/"+run, "")); err == nil {
		t.Fatal("answered")
	}
	e.becomes(`idp_workspace_http_requests_total{route="GET /v1/workspaces/{ws}/runs/{run}",status="499"}`, "2")
	e.becomes("idp_workspace_http_in_flight_requests", "0")
	if strings.Contains(e.metrics(), run) || strings.Contains(e.metrics(), "us-ops") {
		t.Error("a name of the path is in /metrics")
	}
}

// The two streams, open for as long as the page is: counted once when they end, never timed, and seen while they are open.
func TestAnOpenStreamIsSeenAndNotTimed(t *testing.T) {
	const events = `{route="GET /v1/workspaces/{ws}/runs/{run}/events"`
	r := newRelay(t, time.Hour, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-req.Context().Done()
	})
	poll := api.StreamPoll
	api.StreamPoll = 50 * time.Millisecond
	t.Cleanup(func() { api.StreamPoll = poll })
	for i, stream := range []struct{ path, labels string }{
		{"/v1/workspaces/us-ops/inbox/stream", `{route="GET /v1/workspaces/{ws}/inbox/stream"`},
		{"/v1/workspaces/us-ops/runs/" + r.run + "/events", events},
	} {
		ctx, leave := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, "GET", r.api.URL+stream.path, nil)
		req.Header.Set("Authorization", "Bearer "+r.tokens["bob"])
		req.Header.Set("Accept", "text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("stream %d: %v %v", i, resp, err)
		}
		r.becomes("idp_workspace_http_open_streams", "1")
		r.becomes("idp_workspace_http_in_flight_requests", "1")
		if v := r.series("idp_workspace_http_requests_total" + stream.labels + `,status="200"}`); v != "" {
			t.Errorf("%s: counted while it is open: %s", stream.path, v)
		}
		leave()
		resp.Body.Close()
		r.becomes("idp_workspace_http_requests_total"+stream.labels+`,status="200"}`, "1")
		r.becomes("idp_workspace_http_open_streams", "0")
		r.becomes("idp_workspace_http_in_flight_requests", "0")
		if v := r.series("idp_workspace_http_request_duration_seconds_count" + stream.labels + "}"); v != "" {
			t.Errorf("%s: timed: %s", stream.path, v)
		}
	}
	// the same route read as JSON is an ordinary request
	r.host.mu.Lock()
	r.host.stream, r.host.replies = nil, func(recorded) (int, string) { return 200, `{"events":[]}` }
	r.host.mu.Unlock()
	r.must(200, "GET", "/v1/workspaces/us-ops/runs/"+r.run+"/events", "bob", nil)
	r.becomes("idp_workspace_http_request_duration_seconds_count"+events+"}", "1")
	r.becomes("idp_workspace_http_requests_total"+events+`,status="200"}`, "2")
}

// Whether the target refused or could not be reached: a refusal is its answer, and only the other is an outage.
func TestAnInvocationSaysHowItsTargetAnswered(t *testing.T) {
	e := newEnv(t)
	e.orders()
	d := e.app.Dispatcher
	answer := func(rec *recorder, status int) func() {
		return func() { rec.replies = func(recorded) (int, string) { return status, `{"error":{"code":"X"}}` } }
	}
	hostAnswers := e.host.replies
	for _, c := range []struct {
		what     string
		set      func()
		body     map[string]any
		answered int
		series   string
	}{
		{"a run is made", func() { e.host.replies = hostAnswers }, askTheHost, 201, `target="host.run",status="succeeded",outcome="succeeded"`},
		{"idp-host refuses", answer(e.host, 403), askTheHost, 409, `target="host.run",status="failed",outcome="refused"`},
		{"idp-host fails", answer(e.host, 503), askTheHost, 502, `target="host.run",status="failed",outcome="unavailable"`},
		{"a decision is taken", func() {}, askTheEER, 201, `target="eer.decision",status="succeeded",outcome="succeeded"`},
		{"idp-eer refuses", answer(e.eer, 409), askTheEER, 409, `target="eer.decision",status="failed",outcome="refused"`},
		{"idp-eer fails", answer(e.eer, 500), askTheEER, 502, `target="eer.decision",status="failed",outcome="unavailable"`},
		{"an app takes it", func() {}, askTheHook, 201, `target="webhook",status="succeeded",outcome="succeeded"`},
		{"an app refuses", answer(e.hook, 422), askTheHook, 409, `target="webhook",status="failed",outcome="refused"`},
		{"an app fails: recorded as TARGET_REJECTED, and yet it is down", answer(e.hook, 503), askTheHook, 409, `target="webhook",status="failed",outcome="unavailable"`},
	} {
		c.set()
		e.must(c.answered, "POST", invokePath, "bob", c.body)
		if v := e.series("idp_workspace_invocations_total{" + c.series + "}"); v != "1" {
			t.Errorf("%s: {%s} is %q", c.what, c.series, v)
		}
	}
	// not reached at all
	d.Host.Endpoint, d.EER.Endpoint = "http://127.0.0.1:1", "http://127.0.0.1:1"
	e.hook.srv.Close()
	for target, body := range map[string]map[string]any{"host.run": askTheHost, "eer.decision": askTheEER, "webhook": askTheHook} {
		e.must(502, "POST", invokePath, "bob", body)
		if v := e.series(`idp_workspace_invocations_total{target="` + target + `",status="failed",outcome="unavailable"}`); v != "2" {
			t.Errorf("%s, not reached: %q", target, v)
		}
	}
	if n := strings.Count(e.metrics(), "\nidp_workspace_invocations_total{"); n != 9 {
		t.Errorf("%d series, want 3 targets x 3 outcomes", n)
	}
}

func TestTheDatabaseIsAGaugeOfTheProcess(t *testing.T) {
	e := newEnv(t)
	if v := e.series("idp_workspace_db_up"); v != "1" {
		t.Errorf("up: %q", v)
	}
	e.store.Close()
	if v := e.series("idp_workspace_db_up"); v != "0" {
		t.Errorf("down: %q", v)
	}
	if v := e.series(`idp_workspace_info{version="it"}`); v != "1" {
		t.Errorf("the rest of the scrape: %q", v)
	}
}
