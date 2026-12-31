package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"idp-workspace/internal/authorization"
)

// What a schedule asks idp-host besides starting a run (ADR-0001 D131): whether a run it may have started is there, a fresh credential for a run that goes
// on, and the end of one that may not.

// RunIDOf is the id of the run that an invocation starts.
func RunIDOf(invocation string) string { return "ws_" + strings.ReplaceAll(invocation, "-", "") }

// HostRun is a run as idp-host has it.
type HostRun struct{ hostRun }

// Result is what an invocation that started the run keeps of it.
func (r *HostRun) Result(status int) json.RawMessage { return r.result(status) }

func (d *Dispatcher) hostFor() (*Downstream, *Failure) {
	if d == nil || d.Host == nil {
		return nil, failure("TARGET_UNAVAILABLE", 0, "no idp-host is configured")
	}
	return d.Host, nil
}

// FindRun reads a run by its id. nil without a failure: idp-host itself says that it has none of this member's. Every other answer that is not the run
// is a failure, and says nothing about whether there is one.
func (d *Dispatcher) FindRun(ctx context.Context, p authorization.Principal, runID string) (*HostRun, *Failure) {
	host, f := d.hostFor()
	if f != nil {
		return nil, f
	}
	var out HostRun
	status, f := host.Do(ctx, p, http.MethodGet, "/v1/runs/"+url.PathEscape(runID), "", nil, &out.hostRun)
	switch {
	case f != nil && status == http.StatusNotFound && f.Given() == "NOT_FOUND":
		return nil, nil
	case f != nil:
		return nil, f
	case out.RunID != runID:
		return nil, failure("TARGET_UNAVAILABLE", status, "malformed answer")
	}
	return &out, nil
}

// topUpWithin is how long a top-up may take: idp-host bounds its two token exchanges at 15 s.
const topUpWithin = 25 * time.Second

// TopUp gives a run that goes on a fresh credential of the member's (idp.telos.host 1.28.0); it says when that one expires, nil when the run was created
// without any. Asked again within 30 seconds, idp-host answers with what it has and exchanges nothing.
func (d *Dispatcher) TopUp(ctx context.Context, p authorization.Principal, runID string) (*time.Time, *Failure) {
	host, f := d.hostFor()
	if f != nil {
		return nil, f
	}
	var out struct {
		ExpiresAt *time.Time `json:"expiresAt"`
	}
	token, err := host.bearer(p)
	if err != nil {
		return nil, host.noCredential(err)
	}
	_, f = host.send(ctx, token, topUpWithin, http.MethodPost, "/v1/runs/"+url.PathEscape(runID)+"/credential", "", nil, &out, nil)
	return out.ExpiresAt, f
}

// CancelRun ends a run.
func (d *Dispatcher) CancelRun(ctx context.Context, p authorization.Principal, runID string) *Failure {
	host, f := d.hostFor()
	if f != nil {
		return f
	}
	_, f = host.Do(ctx, p, http.MethodPost, "/v1/runs/"+url.PathEscape(runID)+"/cancel", "", nil, nil)
	return f
}
