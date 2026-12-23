package dispatch

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"math/big"
	"slices"
	"testing"
	"time"

	"idp-workspace/internal/apptoken"
	"idp-workspace/internal/files"
	"idp-workspace/internal/workspace"
)

// D99: a refusal is an answer; only no answer, or a 5xx, is an outage of the target.
func TestAnOutcomeTellsARefusalFromAnOutage(t *testing.T) {
	for _, c := range []struct {
		what string
		f    *Failure
		want string
	}{
		{"it was done", nil, "succeeded"},
		{"no answer", failure("TARGET_UNAVAILABLE", 0, ""), "unavailable"},
		{"a 5xx", failure("TARGET_UNAVAILABLE", 503, ""), "unavailable"},
		{"an answer that cannot be read", failure("TARGET_UNAVAILABLE", 200, ""), "unavailable"},
		{"an app's 5xx", failure("TARGET_REJECTED", 500, ""), "unavailable"},
		{"an app's 4xx", failure("TARGET_REJECTED", 499, ""), "refused"},
		{"an app's redirect", failure("TARGET_REJECTED", 302, ""), "refused"},
		{"what the workspace cannot forward", failure("TARGET_UNSUPPORTED", 0, ""), "refused"},
		{"an input that names no execution", failure("INVALID_INPUT", 0, ""), "refused"},
		{"a file ticket that could not be signed", failure("INTERNAL", 0, ""), "internal"},
		{"no credential", (&Downstream{}).noCredential(errors.New("x")), "credential"},
		{"an address no request can be made for", (&Downstream{}).noRequest(errors.New("x")), "unavailable"},
	} {
		if got := c.f.Outcome(); got != c.want || !slices.Contains(Outcomes, got) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// brokenTicketer signs nothing: its key was good when the signer was made.
func brokenTicketer(t *testing.T) *files.Ticketer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := apptoken.New("https://workspace.example", key)
	if err != nil {
		t.Fatal(err)
	}
	key.D = new(big.Int)
	return &files.Ticketer{Signer: s, TTL: time.Hour}
}

// D103: what failed before the target was called is told from what the target did, through the calls that can fail so. What a member is told of it is
// what it was: the code and the text.
func TestAFailureBeforeTheTargetIsNotTheTargets(t *testing.T) {
	var got seen
	srv := fake(t, 202, `{"runId":"r","threadId":"t","status":"QUEUED"}`, &got)
	up := func() *Downstream { return &Downstream{Name: "idp-host", Endpoint: srv.URL, Auth: AuthForward} }
	locked := func() *Downstream {
		return &Downstream{Name: "idp-x", Endpoint: srv.URL, Auth: AuthStatic, Token: func() (string, error) { return "", errors.New("no token") }}
	}
	run := req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "a"}, `{"message":"hi"}`)
	decision := req(workspace.Target{Kind: workspace.TargetEERDecision, Decision: "approve"}, `{"executionId":"execution:7f3a"}`)
	hook := func(url string) Request { return req(workspace.Target{Kind: workspace.TargetWebhook, URL: url}, `{}`) }
	for _, c := range []struct {
		what                string
		d                   *Dispatcher
		r                   Request
		code, said, outcome string
	}{
		{"the ticket for what a run delivers is not signed", &Dispatcher{Host: up(), Tickets: brokenTicketer(t)}, run, "INTERNAL", "the file ticket could not be made", "internal"},
		{"the ticket for an attached file is not signed", &Dispatcher{Host: up(), Tickets: brokenTicketer(t)}, withFiles(run), "INTERNAL", "the file ticket could not be made", "internal"},
		{"no credential for idp-host", &Dispatcher{Host: locked()}, run, "TARGET_UNAVAILABLE", "no credential for idp-x: no token", "credential"},
		{"no credential for idp-eer", &Dispatcher{EER: locked()}, decision, "TARGET_UNAVAILABLE", "no credential for idp-x: no token", "credential"},
		{"no secret to sign a webhook with", &Dispatcher{}, hook(srv.URL), "TARGET_UNAVAILABLE", "no webhook signing secret is configured", "credential"},
		// these stay as they were: there is no such system, or the app's manifest names no address
		{"no idp-host", &Dispatcher{}, run, "TARGET_UNAVAILABLE", "no idp-host is configured", "unavailable"},
		{"no idp-eer", &Dispatcher{}, decision, "TARGET_UNAVAILABLE", "no idp-eer is configured", "unavailable"},
		{"a webhook address that is none", &Dispatcher{WebhookSecret: []byte("0123456789abcdef0123456789abcdef")}, hook("http://apps.internal:80a/x"), "TARGET_UNAVAILABLE", "", "unavailable"},
	} {
		_, f := c.d.Dispatch(context.Background(), c.r)
		if f == nil || f.Code != c.code || f.Status != 0 || (c.said != "" && f.Message != c.said) {
			t.Errorf("%s: %v", c.what, f)
		}
		if o := f.Outcome(); o != c.outcome {
			t.Errorf("%s: %q, want %q", c.what, o, c.outcome)
		}
		if got.path != "" {
			t.Errorf("%s: the target was called: %s", c.what, got.path)
		}
	}
}
