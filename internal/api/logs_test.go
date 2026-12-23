package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
)

// D104: the two log lines any route can end in name the route and never the path, and the cause names the system's address and not what was asked of
// it. Through Handler(): the pattern is the mux's.
func TestAFailedRequestIsLoggedUnderItsRoute(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	var log bytes.Buffer
	m := newMetered(t, authorization.RoleMember)
	m.Log = slog.New(slog.NewJSONHandler(&log, nil))
	m.Store = &postgres.Store{Pool: pool}
	m.CMI = &dispatch.Downstream{Name: "idp-cmi", Endpoint: "http://127.0.0.1:1", Auth: dispatch.AuthStatic, Token: func() (string, error) { return "cmi-token", nil }}
	m.start()
	for _, c := range []struct {
		what, path   string
		status       int
		msg, route   string
		field, holds string
	}{
		{"the database does not answer", "/v1/workspaces/acme-of-this-test/runs/ws_7f3a", 500, "request failed", "GET /v1/workspaces/{ws}/runs/{run}", "error", "closed pool"},
		{"idp-cmi does not answer", "/v1/knowledge/documents?owner=ws_7f3a", 502, "a call to another system failed", "GET /v1/knowledge/documents", "cause", "Get http://127.0.0.1:1: dial tcp"},
		{"idp-cmi does not answer about one document", "/v1/knowledge/documents/ws_7f3a", 502, "a call to another system failed", "GET /v1/knowledge/documents/{id}", "cause", "Get http://127.0.0.1:1: dial tcp"},
	} {
		log.Reset()
		if rec, p := m.do("GET", c.path, "x"); p != nil || rec.Code != c.status {
			t.Fatalf("%s: %d %s, panic %v", c.what, rec.Code, rec.Body, p)
		}
		var line map[string]any
		if err := json.Unmarshal(log.Bytes(), &line); err != nil {
			t.Fatalf("%s: not one line: %v: %s", c.what, err, log.String())
		}
		said, _ := line[c.field].(string)
		if _, path := line["path"]; path || line["msg"] != c.msg || line["route"] != c.route || !strings.Contains(said, c.holds) {
			t.Errorf("%s: the log: %s", c.what, log.String())
		}
		for _, id := range []string{"ws_7f3a", "acme-of-this-test", "?"} {
			if strings.Contains(log.String(), id) {
				t.Errorf("%s: the log has %q: %s", c.what, id, log.String())
			}
		}
	}
}

// D104: the run is a field of the line; the address of its events, with the run and the event read last in it, is not there. Why there was no
// credential is said, which the raw error keeps back.
func TestWhyARunsEventsAreNotRelayedNamesNoPath(t *testing.T) {
	const run, path = "ws_7f3a", "/v1/runs/ws_7f3a/events"
	bob := authorization.Principal{Subject: "bob", Token: "bob-token"}
	exchange := &dispatch.Exchanger{TokenURL: "http://127.0.0.1:1/realms/of-this-test/token", ClientSecret: func() (string, error) { return "s3cret", nil }, Audience: "idp-host"}
	for _, c := range []struct {
		what string
		ds   *dispatch.Downstream
		why  string // "" = nothing is logged
	}{
		{"an address that is no URL", &dispatch.Downstream{Endpoint: "http://idp-host.internal:8450/%zz"}, `parse http://idp-host.internal:8450: invalid URL escape "%zz"`},
		{"the token endpoint does not answer", &dispatch.Downstream{Auth: dispatch.AuthExchange, Exchange: exchange}, "token endpoint unreachable: Post http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused"},
		{"the token's file cannot be read", &dispatch.Downstream{Auth: dispatch.AuthStatic, Token: func() (string, error) {
			return "", transport.Hide("the credential could not be read", errors.New("open /run/secrets/host/token: permission denied"))
		}}, "the credential could not be read: open /run/secrets/host/token: permission denied"},
		{"idp-host does not answer", &dispatch.Downstream{Endpoint: "http://127.0.0.1:1"}, ""},
	} {
		var log bytes.Buffer
		w := httptest.NewRecorder()
		(&API{Log: slog.New(slog.NewJSONHandler(&log, nil))}).relayStream(w, httptest.NewRequest(http.MethodGet, "/v1/workspaces/acme/runs/ws_7f3a/events?after=evt-4711", nil), c.ds, bob, run, path)
		if w.Code != http.StatusBadGateway {
			t.Errorf("%s: %d %s", c.what, w.Code, w.Body)
		}
		if c.why == "" {
			if log.Len() != 0 {
				t.Errorf("%s: the log: %s", c.what, log.String())
			}
			continue
		}
		var line map[string]any
		if err := json.Unmarshal(log.Bytes(), &line); err != nil {
			t.Fatalf("%s: not one line: %v: %s", c.what, err, log.String())
		}
		if line["msg"] != "a run's events cannot be relayed" || line["run"] != run || line["error"] != c.why {
			t.Errorf("%s: the log: %s", c.what, log.String())
		}
		if strings.Count(log.String(), run) != 1 || strings.Contains(log.String(), "evt-4711") || strings.Contains(log.String(), "of-this-test") || strings.Contains(log.String(), "bob-token") {
			t.Errorf("%s: the log has more of the address than it should: %s", c.what, log.String())
		}
	}
}
