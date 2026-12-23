package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
)

// T1, T4 (ADR-0001 D80): what the API says of a call that failed names no address and no file, and the log says why, once, without the credential.
func TestWhyACallFailedIsForTheLog(t *testing.T) {
	const file = "/run/secrets/host/token"
	// an address nothing listens on. Not that of a server just closed: a fake started after it may be given the same port, and then what should
	// not be reached is
	down := struct{ URL string }{"http://127.0.0.1:1"}
	unreadable := &dispatch.Downstream{Name: "idp-host", Endpoint: down.URL, Auth: dispatch.AuthStatic,
		Token: func() (string, error) {
			return "", transport.Hide("the credential could not be read", errors.New("open "+file+": permission denied"))
		}}
	bob := authorization.Principal{Subject: "bob", Token: "bob-token"}
	relay := func(ds *dispatch.Downstream) error {
		_, _, err := relayJSON(context.Background(), ds, bob, http.MethodGet, "/v1/runs/ws_1", nil)
		return err
	}
	memory := func(ds *dispatch.Downstream) error {
		ds.Name = "idp-cmi"
		_, f := dispatch.ListMemory(context.Background(), ds, bob)
		return memoryProblem(f)
	}
	for name, c := range map[string]struct {
		err         error
		said, cause string
	}{
		"the relay, no credential":       {relay(unreadable), "no credential for idp-host: the credential could not be read", file},
		"the relay, no request":          {relay(&dispatch.Downstream{Endpoint: "http://idp-host.internal:8450/%zz"}), "the workspace could not reach idp-host", "idp-host.internal"},
		"the relay, not reached":         {relay(&dispatch.Downstream{Endpoint: down.URL}), "idp-host is unreachable", down.URL},
		"the memory, not reached":        {memory(&dispatch.Downstream{Endpoint: down.URL}), "idp-cmi unreachable", down.URL},
		"the memory, refused":            {memory(hostDouble(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(409) })), "idp-cmi answered 409 HTTP_409", "http://127.0.0.1:"},
		"the knowledge base, no request": {unreachable((&dispatch.Failure{Cause: errors.New("dial " + down.URL)}), errors.New("x")), "idp-cmi is unreachable", down.URL},
	} {
		var log bytes.Buffer
		a := &API{Log: slog.New(slog.NewTextHandler(&log, nil))}
		w := httptest.NewRecorder()
		a.writeError(w, httptest.NewRequest(http.MethodGet, "/v1/me/memory", nil), c.err)
		var out struct {
			Error map[string]string `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadGateway || out.Error["message"] != c.said || len(out.Error) != 2 {
			t.Errorf("%s: %d %s, want %q", name, w.Code, w.Body, c.said)
		}
		// the request came through no mux here, so it has no pattern: the log says so, and not the path (D104)
		if strings.Count(log.String(), "\n") != 1 || !strings.Contains(log.String(), " route=unmatched ") || !strings.Contains(log.String(), c.cause) || strings.Contains(log.String(), "bob-token") {
			t.Errorf("%s: the log: %s", name, log.String())
		}
	}
	// what is nobody's failure to reach something is not logged
	var log bytes.Buffer
	(&API{Log: slog.New(slog.NewTextHandler(&log, nil))}).writeError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), transport.Fail(404, "NOT_FOUND", "x"))
	if log.Len() != 0 {
		t.Errorf("logged: %s", log.String())
	}
}
