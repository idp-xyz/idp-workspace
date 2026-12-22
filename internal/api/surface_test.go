package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
)

// The refresh of a surface without the database (platform docs/adr/surface-refresh-design.md 2.4; ADR-0001 D53, D54): what a request body may be,
// what of it reaches idp-host, and how idp-host's answers are told.

func TestARefreshBodyIsReadStrictlyAndWrittenAgain(t *testing.T) {
	for _, c := range []struct{ name, body, sent string }{
		{"one value", `{"set":{"/targetPct":41}}`, `{"set":{"/targetPct":41}}`},
		{"no value", `{"set":{}}`, `{"set":{}}`},
		{"a value taken back", `{"set":{"/targetPct":null}}`, `{"set":{"/targetPct":null}}`},
		{"spaces, escapes and another order", " {\n \"s\\u0065t\" : { \"/targetPct\" : 41 , \"/a\":-0 } } ", `{"set":{"/a":0,"/targetPct":41}}`},
	} {
		in, err := decodeSurfaceSet(strings.NewReader(c.body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var got string
		ds := hostDouble(t, func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			got = r.Method + " " + r.URL.Path + " " + string(raw)
			_, _ = io.WriteString(w, `{}`)
		})
		if _, _, err := relaySurface(context.Background(), ds, authorization.Principal{Token: "x"}, http.MethodPost, "ws_1", in); err != nil {
			t.Fatal(err)
		}
		if want := "POST /v1/runs/ws_1/surface/refresh " + c.sent; got != want {
			t.Errorf("%s: idp-host saw %q, want %q", c.name, got, want)
		}
	}
}

func TestARefreshBodyThatIsAnythingElseIsRefused(t *testing.T) {
	many := make([]string, 17)
	for i := range many {
		many[i] = `"/p` + string(rune('a'+i)) + `":1`
	}
	for name, body := range map[string]string{
		"empty": "", "null": `null`, "a list": `[]`, "no set": `{}`, "set is null": `{"set":null}`, "set is a list": `{"set":[]}`,
		"another key": `{"set":{},"graph":{}}`, "another key first": `{"graph":1,"set":{}}`, "set in capitals": `{"SET":{"/targetPct":1}}`,
		"set twice": `{"set":{},"set":{}}`, "a path twice": `{"set":{"/targetPct":1,"/targetPct":2}}`, "a path twice, once escaped": `{"set":{"/targetPct":1,"\u002ftargetPct":2}}`,
		"a string": `{"set":{"/targetPct":"41"}}`, "a bool": `{"set":{"/targetPct":true}}`, "an object": `{"set":{"/targetPct":{"a":1}}}`, "a list value": `{"set":{"/targetPct":[1]}}`,
		"a float": `{"set":{"/targetPct":41.5}}`, "a whole float": `{"set":{"/targetPct":41.0}}`, "an exponent": `{"set":{"/targetPct":4e1}}`,
		"beyond 2^53": `{"set":{"/targetPct":9007199254740992}}`, "beyond 64 bits": `{"set":{"/targetPct":99999999999999999999999}}`,
		"text after it": `{"set":{}} {}`, "cut short": `{"set":{"/targetPct":4`, "not a path": `{"set":{"targetPct":1}}`, "a path with other characters": `{"set":{"/target Pct":1}}`,
		"too many paths": `{"set":{` + strings.Join(many, ",") + `}}`,
		"too long":       `{"set":{"/targetPct":1}` + strings.Repeat(" ", 5000) + `}`,
	} {
		_, err := decodeSurfaceSet(strings.NewReader(body))
		var pb *transport.Problem
		if !errors.As(err, &pb) || pb.Status != http.StatusUnprocessableEntity || pb.Code != "surface.set_invalid" {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(pb.Message, "41") || strings.Contains(pb.Message, "graph") {
			t.Errorf("%s: the message repeats the body: %q", name, pb.Message)
		}
	}
}

func TestIdpHostsRefusalOfARefreshKeepsItsStatusAndCode(t *testing.T) {
	for _, c := range []struct {
		status     int
		answer     string
		wantStatus int
		wantCode   string
	}{
		{404, `{"error":{"code":"NOT_FOUND","message":"run not found"}}`, 404, "NOT_FOUND"},
		{409, `{"error":{"code":"surface.refresh_unavailable","message":"m"}}`, 409, "surface.refresh_unavailable"},
		{409, `{"error":{"code":"surface.source_unusable","message":"m"}}`, 409, "surface.source_unusable"},
		{409, `{"error":{"code":"superseded","message":"m"}}`, 409, "superseded"},
		{422, `{"error":{"code":"surface.set_invalid","message":"m"}}`, 422, "surface.set_invalid"},
		{429, `{"error":{"code":"QUOTA_EXCEEDED","message":"m"}}`, 429, "QUOTA_EXCEEDED"},
		{403, `{"error":{"code":"DELEGATION_REFUSED","message":"m"}}`, 403, "DELEGATION_REFUSED"},
		{410, `{"error":{"code":"GONE","message":"m"}}`, 410, "GONE"},
		{502, `{"error":{"code":"surface.fetch_failed","message":"UPSTREAM"}}`, 502, "surface.fetch_failed"},
		{500, `{"error":{"code":"INTERNAL","message":"UPSTREAM"}}`, 500, "INTERNAL"},
		{503, `<html>UPSTREAM</html>`, 502, "TARGET_UNAVAILABLE"},
		{401, `{"error":{"code":"UNAUTHENTICATED","message":"UPSTREAM"}}`, 403, "DELEGATION_REFUSED"}, // not the member's session that ended, nor a gate of the workspace: FORBIDDEN is the gates'
	} {
		ds := hostDouble(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.answer)
		})
		_, _, err := relaySurface(context.Background(), ds, authorization.Principal{Token: "x"}, http.MethodPost, "ws_1", nil)
		var pb *transport.Problem
		if !errors.As(err, &pb) || pb.Status != c.wantStatus || pb.Code != c.wantCode || strings.Contains(pb.Message, "UPSTREAM") {
			t.Errorf("%d %s: %v", c.status, c.answer, err)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// idp-host takes up to 45 s for a refresh; the read of what is stored keeps the relay's ordinary limit.
func TestARefreshIsGivenLongerThanIdpHostTakes(t *testing.T) {
	left := map[string]time.Duration{}
	ds := &dispatch.Downstream{Endpoint: "http://host", Timeout: 3 * time.Second, HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		at, _ := r.Context().Deadline()
		left[r.Method] = time.Until(at)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`)), Header: http.Header{}}, nil
	})}}
	for _, m := range []string{http.MethodPost, http.MethodGet} {
		if _, _, err := relaySurface(context.Background(), ds, authorization.Principal{Token: "x"}, m, "ws_1", nil); err != nil {
			t.Fatal(err)
		}
	}
	if left["POST"] <= 45*time.Second || left["POST"] > 50*time.Second || left["GET"] > 3*time.Second {
		t.Fatalf("time left when the request is sent: %v", left)
	}
}
