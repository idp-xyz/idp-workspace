package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/connections"
	"idp-workspace/internal/observability"
)

// D97, D98: what the requests leave in /metrics, through the handler as cmd/idp-workspace assembles it. No database: a route answers 403, or it
// panics on the missing store, and the route it is counted under is the same either way.

const metricMarker = "usr-7f3a-of-the-metrics-test"

// roles verifies any token but "bad" and gives the caller these roles.
type roles []string

func (r roles) Verify(_ context.Context, token string) (authorization.Principal, error) {
	if token == "bad" {
		return authorization.Principal{}, errors.New("invalid")
	}
	return authorization.Principal{Tenant: "t", Subject: "caller-of-the-metrics-test", Roles: r}, nil
}

type metered struct {
	*API
	t *testing.T
	h http.Handler
}

func newMetered(t *testing.T, caller ...string) *metered {
	a := &API{Auth: roles(caller), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), WebDir: t.TempDir(), Metrics: observability.NewMetrics(), Version: "9.9.9-test"}
	return &metered{API: a, t: t}
}

func (m *metered) start() *metered {
	m.h = observability.HTTPMiddleware(sdktrace.NewTracerProvider(), "idp-workspace/api", m.Handler())
	return m
}

// do sends one request; the second result is what the handler panicked with.
func (m *metered) do(method, path, token string) (rec *httptest.ResponseRecorder, panicked any) {
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec = httptest.NewRecorder()
	defer func() { panicked = recover() }()
	m.h.ServeHTTP(rec, req)
	return rec, nil
}

func (m *metered) text() string {
	rec := httptest.NewRecorder()
	m.Metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

// want fails for each series (`name{labels} value`) that /metrics does not have.
func (m *metered) want(series ...string) {
	m.t.Helper()
	text := m.text()
	for _, s := range series {
		if !strings.Contains("\n"+text, "\n"+s+"\n") {
			m.t.Errorf("no %s", s)
		}
	}
	if m.t.Failed() {
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "idp_workspace") && !strings.Contains(l, "_bucket") {
				m.t.Log(l)
			}
		}
	}
}

var countedRoute = regexp.MustCompile(`(?m)^idp_workspace_http_requests_total\{route="([^"]*)",status="\d+"\} (\d+)$`)

func TestEveryRouteIsCountedUnderItsPattern(t *testing.T) {
	for name, on := range map[string]bool{"connected services on": true, "off": false} {
		t.Run(name, func(t *testing.T) {
			m := newMetered(t)
			if on {
				m.Connections = &connections.Service{}
			}
			m.start()
			wildcard, want := regexp.MustCompile(`\{[^}]+\}`), map[string]string{}
			for _, pattern := range m.Routes() {
				method, path, _ := strings.Cut(pattern, " ")
				m.do(method, wildcard.ReplaceAllString(path, metricMarker), "x")
				want[pattern] = "1"
			}
			if len(want) < 70 {
				t.Fatalf("only %d routes were walked", len(want))
			}
			got := map[string]string{}
			for _, s := range countedRoute.FindAllStringSubmatch(m.text(), -1) {
				got[s[1]] += s[2]
			}
			for p := range want {
				if got[p] != "1" {
					t.Errorf("%s: counted %q times", p, got[p])
				}
			}
			for p := range got {
				if want[p] == "" {
					t.Errorf("a count for %q, which is no route", p)
				}
			}
			if strings.Contains(m.text(), metricMarker) {
				t.Error("an id of a path is in /metrics")
			}
		})
	}
}

func TestARequestWithoutAHandlerIsCountedUnderTheRouteItAskedFor(t *testing.T) {
	member := "/api/v1/workspaces/" + metricMarker + "/members/" + metricMarker
	for _, c := range []struct {
		what, method, path, token string
		caller                    []string
		status                    int
		route                     string
	}{
		{"no token", "DELETE", member, "", nil, 401, "DELETE /api/v1/workspaces/{ws}/members/{subject}"},
		{"a token that is refused", "POST", "/v1/workspaces/" + metricMarker + "/actions/invoke", "bad", nil, 401, "POST /v1/workspaces/{ws}/actions/invoke"},
		{"no token and no such route", "POST", "/v1/nowhere/" + metricMarker, "", nil, 401, "unmatched"},
		{"the credential that is for erasures only", "GET", "/v1/workspaces/" + metricMarker + "/inbox", "x", []string{authorization.RoleEraser}, 403, "GET /v1/workspaces/{ws}/inbox"},
		{"no such route, GET: the shell's catch-all", "GET", "/v1/nowhere/" + metricMarker, "x", nil, 404, "GET /"},
		{"no such route, POST: the catch-all is for GET", "POST", "/v1/nowhere/" + metricMarker, "x", nil, 405, "unmatched"},
		{"a method the route does not have", "PATCH", member, "x", nil, 405, "unmatched"},
		{"a path that is redirected to its clean form", "DELETE", "/api/v1//workspaces/us-ops/members/" + metricMarker, "x", nil, 307, "DELETE /api/v1/workspaces/{ws}/members/{subject}"},
		{"alive", "GET", "/healthz?subject=" + metricMarker, "", nil, 200, "GET /healthz"},
		{"version", "GET", "/version", "", nil, 200, "GET /version"},
	} {
		t.Run(c.what, func(t *testing.T) {
			m := newMetered(t, c.caller...).start()
			rec, panicked := m.do(c.method, c.path, c.token)
			if panicked != nil {
				t.Fatalf("the route's handler ran: %v", panicked) // it has no store to work with
			}
			if rec.Code != c.status {
				t.Fatalf("answered %d, want %d", rec.Code, c.status)
			}
			m.want(fmt.Sprintf(`idp_workspace_http_requests_total{route="%s",status="%d"} 1`, c.route, c.status))
			timed := strings.Contains(m.text(), `idp_workspace_http_request_duration_seconds_count{route="`+c.route+`"} 1`)
			if timed != (c.status != 401) { // a refusal takes no time and would hide how slow the route is
				t.Errorf("a %d is timed: %v", c.status, timed)
			}
			if strings.Contains(m.text(), metricMarker) {
				t.Error("an id of the request is in /metrics")
			}
		})
	}
}

func TestAPanicIsCountedAs500AndGoesOn(t *testing.T) {
	m := newMetered(t, authorization.RoleMember).start()
	if _, panicked := m.do("GET", "/v1/workspaces/"+metricMarker+"/apps", "x"); panicked == nil {
		t.Fatal("the panic did not reach net/http")
	}
	m.want(`idp_workspace_http_requests_total{route="GET /v1/workspaces/{ws}/apps",status="500"} 1`,
		"idp_workspace_http_in_flight_requests 0", "idp_workspace_http_open_streams 0")
}

func TestTheProcessSaysWhichVersionItIs(t *testing.T) {
	m := newMetered(t).start()
	m.want(`idp_workspace_info{version="9.9.9-test"} 1`, "idp_workspace_http_in_flight_requests 0", "idp_workspace_http_open_streams 0")
}
