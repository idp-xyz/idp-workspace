package observability

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExpositionFormat(t *testing.T) {
	m := NewMetrics()
	c := m.Counter("idp_test_total", "A counter.", "method", "outcome")
	c.Inc("tools/call", "OK")
	c.Inc("tools/call", "OK")
	c.Add(3, "prompts/get", `quo"te\n`)
	c.Inc("wrong-arity") // ignored
	h := m.Histogram("idp_test_seconds", "A histogram.", []float64{0.1, 1}, "method")
	h.Observe(0.05, "x")
	h.Observe(0.5, "x")
	h.Observe(5, "x")
	m.GaugeFunc("idp_test_gauge", "A gauge.", []string{"target"}, func() []LabeledValue {
		return []LabeledValue{{Labels: []string{"a"}, Value: 1}, {Labels: []string{"b"}, Value: 0}}
	})
	var b strings.Builder
	m.Write(&b)
	out := b.String()
	for _, want := range []string{
		"# TYPE idp_test_total counter\n",
		`idp_test_total{method="prompts/get",outcome="quo\"te\\n"} 3` + "\n",
		`idp_test_total{method="tools/call",outcome="OK"} 2` + "\n",
		"# TYPE idp_test_seconds histogram\n",
		`idp_test_seconds_bucket{method="x",le="0.1"} 1` + "\n",
		`idp_test_seconds_bucket{method="x",le="1"} 2` + "\n",
		`idp_test_seconds_bucket{method="x",le="+Inf"} 3` + "\n",
		`idp_test_seconds_sum{method="x"} 5.55` + "\n",
		`idp_test_seconds_count{method="x"} 3` + "\n",
		`idp_test_gauge{target="a"} 1` + "\n",
		`idp_test_gauge{target="b"} 0` + "\n",
		"# TYPE process_start_time_seconds gauge\n",
		"# TYPE go_goroutines gauge\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "wrong-arity") {
		t.Error("a sample with the wrong label arity was recorded")
	}
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	resp, _ := http.Get(srv.URL)
	body, _ := io.ReadAll(resp.Body)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain; version=0.0.4") || !strings.Contains(string(body), `idp_test_total{method="tools/call",outcome="OK"} 2`) {
		t.Fatalf("handler: %s %q", resp.Header.Get("Content-Type"), body)
	}
}

func TestHTTPMetricsCountByRouteAndStatus(t *testing.T) {
	m := NewMetrics()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/servers/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	srv := httptest.NewServer(HTTPMetrics(m, "idp_mcp_registry", mux))
	defer srv.Close()
	for i := 0; i < 3; i++ {
		resp, _ := http.Get(srv.URL + "/api/v1/servers/x")
		resp.Body.Close()
	}
	resp, _ := http.Get(srv.URL + "/nope")
	resp.Body.Close()
	var b strings.Builder
	m.Write(&b)
	out := b.String()
	for _, want := range []string{
		`idp_mcp_registry_http_requests_total{route="GET /api/v1/servers/{id}",status="404"} 3`,
		`idp_mcp_registry_http_requests_total{route="unmatched",status="404"} 1`,
		`idp_mcp_registry_http_request_duration_seconds_count{route="GET /api/v1/servers/{id}"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "/servers/x") {
		t.Error("a concrete path leaked into a label (cardinality, privacy)")
	}
}

// D98: what is counted and timed is what became of the request, on every way out of the handler.
func TestHTTPMetricsOnEveryWayOut(t *testing.T) {
	m := NewMetrics()
	during := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) { panic("a bug") })
	mux.HandleFunc("GET /panic-in-stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		panic("a bug")
	})
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(200)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("the writer cannot be flushed: %v", err)
		}
		var b strings.Builder
		m.Write(&b)
		during <- b.String()
	})
	mux.HandleFunc("GET /refused", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	for _, s := range []string{"404", "500", "502"} {
		code := map[string]int{"404": 404, "500": 500, "502": 502}[s]
		mux.HandleFunc("GET /left/"+s, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
	}
	mux.HandleFunc("GET /left/panic", func(http.ResponseWriter, *http.Request) { panic("a bug") })
	h := HTTPMetrics(m, "x", mux)
	send := func(path string) (panicked any) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if strings.HasPrefix(path, "/left/") { // the caller is gone before the answer
			cancel()
		}
		defer func() { panicked = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", path, nil))
		return nil
	}
	for _, path := range []string{"/ok", "/stream", "/refused", "/left/404", "/left/500", "/left/502"} {
		if p := send(path); p != nil {
			t.Fatalf("%s: %v", path, p)
		}
	}
	for _, path := range []string{"/panic", "/panic-in-stream", "/left/panic"} {
		if send(path) != "a bug" {
			t.Errorf("%s: the panic was swallowed", path)
		}
	}
	open := <-during
	for _, want := range []string{"x_http_in_flight_requests 1\n", "x_http_open_streams 1\n"} {
		if !strings.Contains(open, want) {
			t.Errorf("while the stream is open: no %q", want)
		}
	}
	var b strings.Builder
	m.Write(&b)
	timed := func(route string) string { return `x_http_request_duration_seconds_count{route="GET ` + route + `"}` }
	for _, want := range []string{
		`x_http_requests_total{route="GET /ok",status="200"} 1`, timed("/ok") + " 1",
		`x_http_requests_total{route="GET /stream",status="200"} 1`,
		`x_http_requests_total{route="GET /refused",status="401"} 1`,
		`x_http_requests_total{route="GET /panic",status="500"} 1`, timed("/panic") + " 1",
		`x_http_requests_total{route="GET /panic-in-stream",status="500"} 1`,
		`x_http_requests_total{route="GET /left/404",status="404"} 1`, // answered as it would have been
		`x_http_requests_total{route="GET /left/500",status="499"} 1`,
		`x_http_requests_total{route="GET /left/502",status="499"} 1`, timed("/left/502") + " 1",
		`x_http_requests_total{route="GET /left/panic",status="500"} 1`, // a bug stays a bug, whoever has left
		"x_http_in_flight_requests 0", "x_http_open_streams 0",
	} {
		if !strings.Contains(b.String(), want+"\n") {
			t.Errorf("no %s", want)
		}
	}
	for _, route := range []string{"/stream", "/refused", "/panic-in-stream"} {
		if strings.Contains(b.String(), timed(route)) {
			t.Errorf("%s is timed", route)
		}
	}
	if t.Failed() {
		t.Log(b.String())
	}
}

// The listener starts before the handler registers its metrics: a scrape that comes in between must not read the maps while they are written
// (without the copy: "fatal error: concurrent map iteration and map write", which no recover stops; with -race: a data race).
func TestAScrapeWhileMetricsAreRegistered(t *testing.T) {
	m := NewMetrics()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 300 {
			n := fmt.Sprintf("x_%d", i)
			m.Counter(n+"_total", "A counter.", "l").Inc("v")
			m.Histogram(n+"_seconds", "A histogram.", DurationBuckets).Observe(1)
			m.GaugeFunc(n, "A gauge.", nil, func() []LabeledValue { return []LabeledValue{{Value: 1}} })
		}
	}()
	for scraping := true; scraping; {
		select {
		case <-done:
			scraping = false
		default:
		}
		var b strings.Builder
		m.Write(&b)
		if !scraping && !strings.Contains(b.String(), "x_299_seconds_count 1\n") {
			t.Error("the last metric is missing")
		}
	}
}
