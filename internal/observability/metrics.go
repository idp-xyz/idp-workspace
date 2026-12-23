package observability

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"mime"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Metrics (M5): counters, histograms and gauge callbacks exposed in the Prometheus text format on a
// separate listener (IDP_METRICS_LISTEN), never on the data plane port. Written by hand: the
// exposition format is a few dozen lines and keeps the client library out of the supply chain.
// Label values never carry subjects, tokens, arguments or URIs (targets, route patterns, statuses and outcomes only).

// Metrics is a registry of instruments.
type Metrics struct {
	mu         sync.Mutex
	counters   map[string]*CounterVec
	histograms map[string]*HistogramVec
	gauges     map[string]*gaugeFunc
	start      time.Time
}

// NewMetrics returns an empty registry with process_start_time_seconds and go_goroutines.
func NewMetrics() *Metrics {
	m := &Metrics{counters: map[string]*CounterVec{}, histograms: map[string]*HistogramVec{}, gauges: map[string]*gaugeFunc{}, start: time.Now()}
	m.GaugeFunc("process_start_time_seconds", "Start time of the process since unix epoch in seconds.", nil,
		func() []LabeledValue { return []LabeledValue{{Value: float64(m.start.Unix())}} })
	m.GaugeFunc("go_goroutines", "Number of goroutines that currently exist.", nil,
		func() []LabeledValue { return []LabeledValue{{Value: float64(runtime.NumGoroutine())}} })
	return m
}

// CounterVec is a monotonically increasing counter with labels.
type CounterVec struct {
	name, help string
	labels     []string
	mu         sync.Mutex
	values     map[string]float64 // key: joined label values
}

// Inc adds 1 for the label values.
func (c *CounterVec) Inc(labelValues ...string) { c.Add(1, labelValues...) }

// Add adds v for the label values.
func (c *CounterVec) Add(v float64, labelValues ...string) {
	if len(labelValues) != len(c.labels) {
		return
	}
	c.mu.Lock()
	c.values[key(labelValues)] += v
	c.mu.Unlock()
}

// HistogramVec is a cumulative histogram with labels.
type HistogramVec struct {
	name, help string
	labels     []string
	buckets    []float64 // upper bounds, ascending
	mu         sync.Mutex
	series     map[string]*histogram
}

type histogram struct {
	counts []float64 // per bucket (not cumulative)
	sum    float64
	count  float64
}

// Observe records v for the label values.
func (h *HistogramVec) Observe(v float64, labelValues ...string) {
	if len(labelValues) != len(h.labels) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	k := key(labelValues)
	s := h.series[k]
	if s == nil {
		s = &histogram{counts: make([]float64, len(h.buckets))}
		h.series[k] = s
	}
	for i, b := range h.buckets {
		if v <= b {
			s.counts[i]++
			break
		}
	}
	s.sum += v
	s.count++
}

// LabeledValue is one sample of a gauge.
type LabeledValue struct {
	Labels []string
	Value  float64
}

type gaugeFunc struct {
	help   string
	labels []string
	fn     func() []LabeledValue
}

// DurationBuckets suit request latencies from 1 ms to ~1 min.
var DurationBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// Counter registers (or returns) a counter.
func (m *Metrics) Counter(name, help string, labels ...string) *CounterVec {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.counters[name]; ok {
		return c
	}
	c := &CounterVec{name: name, help: help, labels: labels, values: map[string]float64{}}
	m.counters[name] = c
	return c
}

// Histogram registers (or returns) a histogram.
func (m *Metrics) Histogram(name, help string, buckets []float64, labels ...string) *HistogramVec {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.histograms[name]; ok {
		return h
	}
	h := &HistogramVec{name: name, help: help, labels: labels, buckets: buckets, series: map[string]*histogram{}}
	m.histograms[name] = h
	return h
}

// GaugeFunc registers a gauge whose samples are computed at scrape time.
func (m *Metrics) GaugeFunc(name, help string, labels []string, fn func() []LabeledValue) {
	m.mu.Lock()
	m.gauges[name] = &gaugeFunc{help: help, labels: labels, fn: fn}
	m.mu.Unlock()
}

const sep = "\x00"

func key(values []string) string { return strings.Join(values, sep) }

func escape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func labelSet(names, values []string, extra ...string) string {
	if len(names)+len(extra) == 0 {
		return ""
	}
	var parts []string
	for i, n := range names {
		parts = append(parts, n+`="`+escape(values[i])+`"`)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		parts = append(parts, extra[i]+`="`+escape(extra[i+1])+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func fmtFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case v == math.Trunc(v) && math.Abs(v) < 1e15:
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// Write renders the exposition.
func (m *Metrics) Write(w *strings.Builder) {
	m.mu.Lock()
	counters, hists, gauges := maps.Clone(m.counters), maps.Clone(m.histograms), maps.Clone(m.gauges) // a scrape may come while the start still registers
	m.mu.Unlock()
	names := make([]string, 0, len(counters)+len(hists)+len(gauges))
	for n := range counters {
		names = append(names, n)
	}
	for n := range hists {
		names = append(names, n)
	}
	for n := range gauges {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if c, ok := counters[n]; ok {
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", n, escape(c.help), n)
			c.mu.Lock()
			keys := make([]string, 0, len(c.values))
			for k := range c.values {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(w, "%s%s %s\n", n, labelSet(c.labels, strings.Split(k, sep)), fmtFloat(c.values[k]))
			}
			c.mu.Unlock()
		}
		if h, ok := hists[n]; ok {
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", n, escape(h.help), n)
			h.mu.Lock()
			keys := make([]string, 0, len(h.series))
			for k := range h.series {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				s := h.series[k]
				values := strings.Split(k, sep)
				if k == "" {
					values = nil
				}
				cum := 0.0
				for i, b := range h.buckets {
					cum += s.counts[i]
					fmt.Fprintf(w, "%s_bucket%s %s\n", n, labelSet(h.labels, values, "le", fmtFloat(b)), fmtFloat(cum))
				}
				fmt.Fprintf(w, "%s_bucket%s %s\n", n, labelSet(h.labels, values, "le", "+Inf"), fmtFloat(s.count))
				fmt.Fprintf(w, "%s_sum%s %s\n", n, labelSet(h.labels, values), fmtFloat(s.sum))
				fmt.Fprintf(w, "%s_count%s %s\n", n, labelSet(h.labels, values), fmtFloat(s.count))
			}
			h.mu.Unlock()
		}
		if g, ok := gauges[n]; ok {
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", n, escape(g.help), n)
			for _, lv := range g.fn() {
				fmt.Fprintf(w, "%s%s %s\n", n, labelSet(g.labels, lv.Labels), fmtFloat(lv.Value))
			}
		}
	}
}

// Handler serves the exposition.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var b strings.Builder
		m.Write(&b)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
	})
}

// StatusCallerLeft is what a request is counted as when its caller had left and the answer nobody read was a 5xx: a query or a call that ends with the
// request's context fails, and that is not the server's failure. It is a value of the metric only, never an answer.
const StatusCallerLeft = 499

// HTTPMetrics counts requests by route pattern and status, observes their latency and says how many are open. It reads the pattern from the request it
// was given, so what stands between it and the mux has to note it there, as for HTTPMiddleware.
//
// What a request is counted as, on every way out of next (ADR-0001 D98): a panic is a 500, and goes on to net/http; a 5xx whose caller has left is
// StatusCallerLeft. Not timed: an event stream, whose time is how long somebody listened, and a 401, which is quick whatever the route is.
func HTTPMetrics(m *Metrics, prefix string, next http.Handler) http.Handler {
	total := m.Counter(prefix+"_http_requests_total", "HTTP requests by route and status (499: the caller left before a 5xx could be told).", "route", "status")
	dur := m.Histogram(prefix+"_http_request_duration_seconds", "HTTP request latency by route, without event streams and 401s.", DurationBuckets, "route")
	var inFlight, streams atomic.Int64
	open := func(name, help string, n *atomic.Int64) {
		m.GaugeFunc(prefix+name, help, nil, func() []LabeledValue { return []LabeledValue{{Value: float64(n.Load())}} })
	}
	open("_http_in_flight_requests", "HTTP requests being answered now, open event streams among them.", &inFlight)
	open("_http_open_streams", "Event streams open now; each is counted as a request when it ends.", &streams)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		mw := &meteredWriter{statusWriter: statusWriter{ResponseWriter: w, status: http.StatusOK}, streams: &streams}
		inFlight.Add(1)
		returned := false
		defer func() {
			inFlight.Add(-1)
			if mw.stream {
				streams.Add(-1)
			}
			status := mw.status
			if !returned {
				status = http.StatusInternalServerError
			} else if status >= 500 && errors.Is(r.Context().Err(), context.Canceled) {
				status = StatusCallerLeft
			}
			route := r.Pattern
			if route == "" {
				route = "unmatched"
			}
			total.Inc(route, strconv.Itoa(status))
			if !mw.stream && status != http.StatusUnauthorized {
				dur.Observe(time.Since(start).Seconds(), route)
			}
		}()
		next.ServeHTTP(mw, r)
		returned = true
	})
}

// meteredWriter notes that the answer is an event stream when its head is written, which is when the stream opens.
type meteredWriter struct {
	statusWriter
	streams *atomic.Int64
	stream  bool
}

func (w *meteredWriter) WriteHeader(code int) {
	if media, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type")); media == "text/event-stream" && !w.stream {
		w.stream = true
		w.streams.Add(1)
	}
	w.statusWriter.WriteHeader(code)
}

// ServeMetrics starts a listener for /metrics (and /healthz) on addr; "" disables it.
func ServeMetrics(addr string, m *Metrics, log interface{ Info(string, ...any) }) *http.Server {
	if addr == "" {
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "metrics listener: %v\n", err)
		}
	}()
	log.Info("metrics listening", "addr", addr)
	return srv
}
