package dispatch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-workspace/internal/apptoken"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/files"
	"idp-workspace/internal/workspace"
)

// asked is a downstream that remembers what it was sent.
type asked struct {
	mu   sync.Mutex
	all  []askedFor
	srv  *httptest.Server
	repl func(r askedFor) (int, string)
}

type askedFor struct{ Method, Path, Auth, Key, Body string }

func newAsked(t *testing.T, repl func(r askedFor) (int, string)) *asked {
	a := &asked{repl: repl}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		x := askedFor{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key"), string(raw)}
		a.mu.Lock()
		a.all = append(a.all, x)
		a.mu.Unlock()
		st, body := a.repl(x)
		w.WriteHeader(st)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *asked) last() askedFor {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.all) == 0 {
		return askedFor{}
	}
	return a.all[len(a.all)-1]
}

func scheduled() Request {
	return Request{InvocationID: "0f8fad5b-d9cb-469f-a165-70867728950e", Thread: "sch_0f8fad5bd9cb469fa16570867728950e", Unattended: true,
		Principal: authorization.Principal{Tenant: "t", Subject: "bob", TokenSubject: "sub", Token: "offline-access", Offline: true}, App: "orders",
		Action: workspace.ActionContract{Name: "order.review", Target: workspace.Target{Kind: workspace.TargetHostRun, Agent: "order-assistant"}},
		Input:  json.RawMessage("{\"message\": \"Look at \\u4eca天's  orders &<b>\"}")}
}

// D131: what a schedule sends says that nobody is there, names its own conversation, and holds the member's words as they were written.
func TestAScheduledRunSaysThatNobodyIsThere(t *testing.T) {
	host := newAsked(t, func(r askedFor) (int, string) { return 202, `{"runId":"r","threadId":"t","status":"QUEUED"}` })
	d := &Dispatcher{Host: &Downstream{Endpoint: host.srv.URL}}
	signer, err := apptoken.Generate("https://workspace.example")
	if err != nil {
		t.Fatal(err)
	}
	for _, tickets := range []*files.Ticketer{nil, {Signer: signer, TTL: time.Hour}} {
		d.Tickets = tickets
		if _, f := d.Dispatch(context.Background(), scheduled()); f != nil {
			t.Fatal(f)
		}
		var body struct {
			ThreadID string `json:"threadId"`
			RunID    string `json:"runId"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			Props map[string]any `json:"forwardedProps"`
		}
		sent := host.last()
		_ = json.Unmarshal([]byte(sent.Body), &body)
		if body.ThreadID != "sch_0f8fad5bd9cb469fa16570867728950e" || body.RunID != "ws_0f8fad5bd9cb469fa16570867728950e" || sent.Key != body.RunID || body.Props["idp.host/unattended"] != true {
			t.Errorf("sent %s with the key %q", sent.Body, sent.Key)
		}
		if len(body.Messages) != 1 || body.Messages[0].Content != "Look at 今天's  orders &<b>" {
			t.Errorf("the message: %+v", body.Messages)
		}
	}
	by := scheduled()
	by.Unattended, by.Thread = false, ""
	if _, f := d.Dispatch(context.Background(), by); f != nil || strings.Contains(host.last().Body, "unattended") {
		t.Errorf("a member's own run: %s %v", host.last().Body, f)
	}
}

// D131: the token of an offline grant is exchanged plainly, whatever is configured for the members who are there.
func TestAnOfflineTokenIsExchangedPlainly(t *testing.T) {
	sts := newAsked(t, func(r askedFor) (int, string) {
		q, _ := url.ParseQuery(r.Body)
		return 200, `{"access_token":"for-host-` + q.Get("requested_token_type")[len("urn:ietf:params:oauth:token-type:"):] + `","expires_in":300}`
	})
	e := &Exchanger{TokenURL: sts.srv.URL, ClientID: "c", ClientSecret: func() (string, error) { return "s", nil }, Audience: "idp-host", SessionBound: true}
	d := &Downstream{Auth: AuthExchange, Exchange: e}
	here, away := authorization.Principal{Token: "same"}, authorization.Principal{Token: "same", Offline: true}
	for range 2 { // the second time from the cache: the two are kept apart there as well
		if tok, err := d.Bearer(here); err != nil || tok != "for-host-refresh_token" {
			t.Errorf("a member who is there: %q %v", tok, err)
		}
		if tok, err := d.Bearer(away); err != nil || tok != "for-host-access_token" {
			t.Errorf("an offline grant: %q %v", tok, err)
		}
	}
	if len(sts.all) != 2 {
		t.Errorf("%d exchanges", len(sts.all))
	}
}

func TestARunIsLookedUpToppedUpAndCancelled(t *testing.T) {
	status, body := 200, ""
	host := newAsked(t, func(askedFor) (int, string) { return status, body })
	d := &Dispatcher{Host: &Downstream{Endpoint: host.srv.URL, Name: "idp-host"}}
	p := scheduled().Principal
	ctx := context.Background()

	body = `{"runId":"ws_1","threadId":"sch_1","status":"RUNNING","deadlineAt":"2027-01-01T00:30:00Z"}`
	run, f := d.FindRun(ctx, p, "ws_1")
	if f != nil || run == nil || run.Status != "RUNNING" || run.ThreadID != "sch_1" || host.last().Path != "/v1/runs/ws_1" || host.last().Auth != "Bearer offline-access" {
		t.Fatalf("found: %+v %v %+v", run, f, host.last())
	}
	if res := string(run.Result(200)); !strings.Contains(res, `"id":"ws_1"`) || !strings.Contains(res, `"kind":"run"`) || !strings.Contains(res, `"threadId":"sch_1"`) {
		t.Errorf("the result: %s", res)
	}
	for name, c := range map[string]struct {
		status int
		body   string
		none   bool
	}{
		"idp-host has none":                {404, `{"error":{"code":"NOT_FOUND","message":"no such run"}}`, true},
		"a 404 that is not idp-host's own": {404, `<html>no route</html>`, false},
		"another run":                      {200, `{"runId":"ws_2","threadId":"x","status":"RUNNING"}`, false},
		"not well":                         {503, ``, false},
		"no right":                         {403, `{"error":{"code":"FORBIDDEN"}}`, false},
	} {
		status, body = c.status, c.body
		if run, f := d.FindRun(ctx, p, "ws_1"); run != nil || (f == nil) != c.none {
			t.Errorf("%s: %+v %v", name, run, f)
		}
	}

	status, body = 200, `{"expiresAt":"2027-01-01T00:10:00Z"}`
	at, f := d.TopUp(ctx, p, "ws_1")
	if f != nil || at == nil || !at.Equal(time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC)) || host.last().Method != "POST" || host.last().Path != "/v1/runs/ws_1/credential" || host.last().Body != "" {
		t.Errorf("topped up: %v %v %+v", at, f, host.last())
	}
	body = `{"expiresAt":null}`
	if at, f := d.TopUp(ctx, p, "ws_1"); f != nil || at != nil {
		t.Errorf("a run without credentials: %v %v", at, f)
	}
	status, body = 409, `{"error":{"code":"RUN_ENDED","message":"over"}}`
	if _, f := d.TopUp(ctx, p, "ws_1"); f == nil || f.Given() != "RUN_ENDED" || f.Status != 409 {
		t.Errorf("a run that has ended: %+v", f)
	}
	status, body = 200, `{}`
	if f := d.CancelRun(ctx, p, "ws_1"); f != nil || host.last().Path != "/v1/runs/ws_1/cancel" || host.last().Method != "POST" {
		t.Errorf("cancelled: %v %+v", f, host.last())
	}
	d.Host = nil
	if _, f := d.FindRun(ctx, p, "ws_1"); f == nil {
		t.Error("no host")
	}
}
