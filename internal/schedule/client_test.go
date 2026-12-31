package schedule

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWhatTheTokenEndpointSaysOfAGrant(t *testing.T) {
	var status int
	var body string
	var form map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = map[string]string{}
		for k := range r.PostForm {
			form[k] = r.PostForm.Get(k)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := &Client{TokenURL: srv.URL, RevokeURL: srv.URL, ID: "cid", Secret: func() (string, error) { return "s3cret", nil }}
	for _, x := range []struct {
		name    string
		status  int
		body    string
		refused bool
		ok      bool
	}{
		{"taken", 200, `{"access_token":"a","refresh_token":"r2"}`, false, true},
		{"taken, the token stays", 200, `{"access_token":"a"}`, false, true},
		{"refused", 400, `{"error":"invalid_grant","error_description":"Offline user session not found"}`, true, false},
		{"the client is wrong: no refusal of the grant", 401, `{"error":"invalid_client"}`, false, false},
		{"the client may not: no refusal of the grant", 400, `{"error":"unauthorized_client"}`, false, false},
		{"it is not well", 503, `{"error":"invalid_grant"}`, false, false},
		{"a proxy's page", 400, `<html>invalid_grant</html>`, false, false},
		{"no token in it", 200, `{}`, false, false},
	} {
		status, body = x.status, x.body
		tok, err := c.refresh(context.Background(), "r1")
		if (err == nil) != x.ok || errors.Is(err, errRefused) != x.refused {
			t.Errorf("%s: %+v, %v", x.name, tok, err)
		}
		if err != nil && (strings.Contains(err.Error(), "r1") || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "session not found")) {
			t.Errorf("%s: the error tells too much: %v", x.name, err)
		}
	}
	if form["grant_type"] != "refresh_token" || form["refresh_token"] != "r1" || form["client_id"] != "cid" || form["client_secret"] != "s3cret" || form["scope"] != "" {
		t.Errorf("the form of a refresh: %v", form)
	}
	for _, x := range []struct {
		status int
		body   string
		ok     bool
	}{{200, "", true}, {200, `{"error":"invalid_token"}`, true}, {400, `{"error":"invalid_token"}`, true}, {400, `{"error":"unsupported_token_type"}`, false}, {401, `{"error":"invalid_client"}`, false}, {503, "", false}, {404, "", false}} {
		status, body = x.status, x.body
		if err := c.revoke(context.Background(), "r1"); (err == nil) != x.ok {
			t.Errorf("revocation answered %d %s: %v", x.status, x.body, err)
		}
	}
	if form["token"] != "r1" || form["token_type_hint"] != "refresh_token" {
		t.Errorf("the form of a revocation: %v", form)
	}
	srv.Close()
	if _, err := c.refresh(context.Background(), "r1"); err == nil || errors.Is(err, errRefused) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("no answer: %v", err)
	}
}

func TestARefreshThatHangsIsGivenUpInTime(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer srv.Close()
	defer close(stop)
	c := &Client{TokenURL: srv.URL, ID: "cid", Secret: func() (string, error) { return "s", nil }, Timeout: 50 * time.Millisecond}
	start := time.Now()
	if _, err := c.refresh(context.Background(), "r1"); err == nil || errors.Is(err, errRefused) || time.Since(start) > 5*time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
	if refreshHold <= refreshTimeout+verifyTimeout {
		t.Errorf("the lease of a refresh (%s) ends before the refresh does (%s and %s)", refreshHold, refreshTimeout, verifyTimeout)
	}
}
