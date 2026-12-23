package dispatch

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// T1, T4 (ADR-0001 D80): a caller is told which system it was and what it answered, never where it is or which file could not be read. Why is in Cause.
func TestACallerIsToldTheSystemsNameAndNotItsAddress(t *testing.T) {
	var got seen
	const path = "/run/secrets/host/token"
	answers := func(status int, body string) string { return fake(t, status, body, &got).URL }
	// an address nothing listens on. Not that of a server just closed: a fake started after it may be given the same port, and then what should
	// not be reached is
	down := struct{ URL string }{"http://127.0.0.1:1"}
	static := func(err error) *Downstream {
		return &Downstream{Endpoint: "http://127.0.0.1:9", Auth: AuthStatic, Token: func() (string, error) { return "", err }}
	}
	exchange := func(url string, secret error) *Downstream {
		return &Downstream{Endpoint: "http://127.0.0.1:9", Auth: AuthExchange, Exchange: &Exchanger{TokenURL: url, ClientID: "c", ClientSecret: func() (string, error) { return "s3cret", secret }, Audience: "idp-host"}}
	}
	unreadable := transport.Hide("the credential could not be read", errors.New("open "+path+": no such file or directory"))
	for name, c := range map[string]struct {
		ds     *Downstream
		code   string
		status int
		said   string
		cause  string // part of what the log gets
	}{
		"4xx":                               {&Downstream{Endpoint: answers(403, `{"error":{"code":"FORBIDDEN"}}`)}, "TARGET_REJECTED", 403, "idp-host answered 403 FORBIDDEN", "http://127.0.0.1:"},
		"4xx without code":                  {&Downstream{Endpoint: answers(429, `slow down`)}, "TARGET_REJECTED", 429, "idp-host answered 429 HTTP_429", "http://127.0.0.1:"},
		"5xx":                               {&Downstream{Endpoint: answers(503, `{"code":"OVERLOADED"}`)}, "TARGET_UNAVAILABLE", 503, "idp-host answered 503 OVERLOADED", "http://127.0.0.1:"},
		"an address where the code belongs": {&Downstream{Endpoint: answers(502, `{"code":"http://db.internal:5432"}`)}, "TARGET_UNAVAILABLE", 502, "idp-host answered 502 HTTP_502", "db.internal"},
		"not reached":                       {&Downstream{Endpoint: down.URL}, "TARGET_UNAVAILABLE", 0, "idp-host unreachable", "connection refused"},
		"an endpoint that is no URL":        {&Downstream{Endpoint: "http://idp-host.internal:8450/%zz"}, "TARGET_UNAVAILABLE", 0, "the workspace could not reach idp-host", "parse http://idp-host.internal:8450: invalid URL escape"},
		"no credential file":                {static(unreadable), "TARGET_UNAVAILABLE", 0, "no credential for idp-host: the credential could not be read", path},
		"no client secret":                  {exchange("http://sts.internal:7080/token", unreadable), "TARGET_UNAVAILABLE", 0, "no credential for idp-host: client secret: the credential could not be read", path},
		"token endpoint that is none":       {exchange("http://sts.internal:7080/%zz", nil), "TARGET_UNAVAILABLE", 0, "no credential for idp-host: token endpoint unreachable", "parse http://sts.internal:7080: invalid URL escape"},
		"token endpoint not reached":        {exchange(down.URL+"/token", nil), "TARGET_UNAVAILABLE", 0, "no credential for idp-host: token endpoint unreachable", "connection refused"},
		"exchange refused":                  {exchange(answers(400, `{"error":"invalid_token"}`), nil), "TARGET_UNAVAILABLE", 0, "no credential for idp-host: token exchange refused: invalid_token", "invalid_token"},
	} {
		c.ds.Name = "idp-host"
		p := authorization.Principal{Subject: "alice", Token: "user-token"}
		_, do := c.ds.Do(context.Background(), p, http.MethodPost, "/v1/x", "", map[string]string{"message": "the question"}, nil)
		check := func(how string, f *Failure) {
			t.Helper()
			if f == nil {
				t.Errorf("%s, %s: no failure", name, how)
				return
			}
			if f.Code != c.code || f.Status != c.status || f.Message != c.said {
				t.Errorf("%s, %s: %s %d %q, want %s %d %q", name, how, f.Code, f.Status, f.Message, c.code, c.status, c.said)
			}
			why := transport.Cause(f.Cause)
			if !strings.Contains(why, c.cause) {
				t.Errorf("%s, %s: the log does not get why: %q", name, how, why)
			}
			for _, secret := range []string{"user-token", "s3cret", "the question", "/v1/x"} { // and not what was asked for (D104)
				if strings.Contains(why, secret) {
					t.Errorf("%s, %s: the log gets %q", name, how, secret)
				}
			}
		}
		check("Do", do)
		if c.status != 0 {
			continue // Open gives the answer back as it is
		}
		_, open, err := c.ds.Open(context.Background(), p, http.MethodGet, "/v1/x", nil, nil, -1)
		check("Open", open)
		if (err != nil) != (name == "not reached") {
			t.Errorf("%s: Open's transport error: %v", name, err)
		}
	}
	if _, f := (&Downstream{Endpoint: down.URL}).Do(context.Background(), authorization.Principal{Token: "x"}, http.MethodGet, "/", "", nil, nil); f == nil || f.Message != "the target system unreachable" {
		t.Errorf("without a name: %v", f)
	}
}

// The app's own backend keeps its words: its address is the app's, and no address is in them.
func TestAWebhooksFailureNamesNoAddress(t *testing.T) {
	// an address nothing listens on. Not that of a server just closed: a fake started after it may be given the same port, and then what should
	// not be reached is
	down := struct{ URL string }{"http://127.0.0.1:1"}
	d := &Dispatcher{WebhookSecret: []byte("0123456789abcdef0123456789abcdef")}
	if _, f := d.Dispatch(context.Background(), req(workspace.Target{Kind: workspace.TargetWebhook, URL: down.URL}, `{}`)); f == nil || f.Message != "webhook unreachable" {
		t.Errorf("%v", f)
	}
}
