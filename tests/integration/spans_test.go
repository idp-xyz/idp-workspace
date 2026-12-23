package integration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// D96, end to end: what an OTLP collector is sent when an administrator removes a member holds the route's pattern and nothing that says who.
func TestExportedSpansHoldNoIdentifierOfThePath(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", collector.URL+"/v1/traces")
	e := newEnv(t)
	tp := otel.GetTracerProvider().(*sdktrace.TracerProvider) // the one newEnv installed
	defer func() { _ = tp.Shutdown(context.Background()) }()

	const subject, file = "usr-7f3a-leaves-today", "0b9f5c1e-5d0c-4c39-9f43-6a1d2f7e8b90"
	e.must(201, "POST", "/api/v1/workspaces", "alice", map[string]any{"name": "span-ops", "displayName": "Spans"})
	e.must(200, "PUT", "/api/v1/workspaces/span-ops/members/"+subject, "alice", map[string]any{"roles": []string{}})
	e.must(200, "PUT", "/api/v1/workspaces/span-ops/members/bob", "alice", map[string]any{"roles": []string{}})
	e.must(204, "DELETE", "/api/v1/workspaces/span-ops/members/"+subject, "alice", nil)
	e.must(404, "GET", "/v1/workspaces/span-ops/files/"+file, "bob", nil)
	e.must(200, "GET", "/version", "", nil)
	if err := tp.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	names := map[string]int{}
	for _, b := range bodies {
		var doc struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct{ Name string }
				}
			}
		}
		if err := json.Unmarshal([]byte(b), &doc); err != nil {
			t.Fatal(err)
		}
		for _, rs := range doc.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					names[s.Name]++
				}
			}
		}
		for _, id := range []string{subject, file, "span-ops"} {
			if strings.Contains(b, id) {
				t.Errorf("%q was exported", id)
			}
		}
	}
	for name, n := range map[string]int{
		"POST /api/v1/workspaces":                          1,
		"PUT /api/v1/workspaces/{ws}/members/{subject}":    2,
		"DELETE /api/v1/workspaces/{ws}/members/{subject}": 1,
		"GET /v1/workspaces/{ws}/files/{id}":               1,
		"GET /version":                                     1,
	} {
		if names[name] != n {
			t.Errorf("%d spans named %q, want %d", names[name], name, n)
		}
	}
	if t.Failed() {
		t.Logf("exported names: %v", names)
	}
}
