package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/observability"
)

// D96: a span is named after the route's pattern, never the path, which holds members' ids. These tests need no database: the caller has no
// role, so a route refuses it or fails on the missing store, and the span is the same either way.

type noRoles struct{}

func (noRoles) Verify(context.Context, string) (authorization.Principal, error) {
	return authorization.Principal{Tenant: "t", Subject: "caller-of-the-span-test"}, nil
}

const spanMarker = "usr-7f3a-of-the-span-test"

// spanOf sends one request through the handler as cmd/idp-workspace assembles it and returns the span's name and the whole span as exported.
func spanOf(t *testing.T, a *API, h http.Handler, method, path, token string) (string, string) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	traced := observability.HTTPMiddleware(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)), "idp-workspace/api", h)
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	func() {
		defer func() { _ = recover() }() // a handler that got as far as the missing store; net/http does the same
		traced.ServeHTTP(httptest.NewRecorder(), req)
	}()
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("%s %s: %d spans", method, path, len(spans))
	}
	raw, err := observability.Encode(spans.Snapshots())
	if err != nil {
		t.Fatal(err)
	}
	return spans[0].Name, string(raw)
}

func spanAPI(t *testing.T) (*API, http.Handler) {
	a := &API{Auth: noRoles{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), WebDir: t.TempDir()}
	return a, a.Handler()
}

func TestEveryRoutesSpanIsNamedAfterItsPattern(t *testing.T) {
	a, h := spanAPI(t)
	wildcard := regexp.MustCompile(`\{[^}]+\}`)
	withID := 0
	for _, pattern := range a.Routes() {
		method, path, _ := strings.Cut(pattern, " ")
		if wildcard.MatchString(path) {
			withID++
		}
		name, raw := spanOf(t, a, h, method, wildcard.ReplaceAllString(path, spanMarker), "x")
		if name != pattern {
			t.Errorf("%s: the span is named %q", pattern, name)
		}
		if strings.Contains(raw, spanMarker) {
			t.Errorf("%s: the span holds the id of the path: %s", pattern, raw)
		}
	}
	if withID < 40 {
		t.Fatalf("only %d routes with an id in the path were walked", withID)
	}
}

func TestARequestWithoutAHandlerHasASpanWithoutItsPath(t *testing.T) {
	a, h := spanAPI(t)
	member := "/api/v1/workspaces/us-ops/members/" + spanMarker
	for _, c := range []struct{ what, method, path, token, name string }{
		{"no token: refused before the mux, named after the route it asked for", "DELETE", member, "", "DELETE /api/v1/workspaces/{ws}/members/{subject}"},
		{"no token and no such route", "POST", "/v1/nowhere/" + spanMarker, "", "POST (unmatched)"},
		{"a method the route does not have", "PATCH", member, "x", "PATCH (unmatched)"},
		{"no such route", "POST", "/v1/nowhere/" + spanMarker, "x", "POST (unmatched)"},
		{"no such route, GET: the shell's catch-all", "GET", "/v1/nowhere/" + spanMarker, "x", "GET /"},
		{"a page or file of the shell", "GET", "/people/" + spanMarker, "", "GET /"},
		{"a path the mux redirects to its clean form", "DELETE", "/api/v1//workspaces/us-ops/members/" + spanMarker, "x", "DELETE /api/v1/workspaces/{ws}/members/{subject}"},
		{"an id in the query", "GET", "/healthz?subject=" + spanMarker, "", "GET /healthz"},
	} {
		name, raw := spanOf(t, a, h, c.method, c.path, c.token)
		if name != c.name {
			t.Errorf("%s: the span is named %q, want %q", c.what, name, c.name)
		}
		if strings.Contains(raw, spanMarker) {
			t.Errorf("%s: the span holds the id: %s", c.what, raw)
		}
	}
}
