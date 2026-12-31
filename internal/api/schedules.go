package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/actions"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/observability"
	"idp-workspace/internal/schedule"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// Schedules is what the routes of the scheduled runs need (ADR-0001 D129 to D132).
type Schedules struct {
	Grants *schedule.Grants
	Limits postgres.ScheduleLimits
	Kick   func() // has the worker of this process look at once
}

// firingsShown is how many firings of a schedule a member reads.
const firingsShown = 50

func (a *API) scheduleRoutes(mux *routeMux) {
	if a.Schedules == nil {
		// off: the shell's index would otherwise answer the callback, as it answers every path it does not know
		mux.HandleFunc("GET "+schedule.CallbackPath, http.NotFound)
		return
	}
	member, admin := authorization.RoleMember, authorization.RoleAdmin
	mux.Handle("GET /v1/workspaces/{ws}/schedules", a.role(a.scheduleList, member))
	mux.Handle("POST /v1/workspaces/{ws}/schedules", a.role(a.scheduleCreate, member))
	mux.Handle("GET /v1/workspaces/{ws}/schedules/{id}", a.role(a.scheduleGet, member))
	mux.Handle("PATCH /v1/workspaces/{ws}/schedules/{id}", a.role(a.scheduleChange, member))
	mux.Handle("DELETE /v1/workspaces/{ws}/schedules/{id}", a.role(a.scheduleDelete, member))
	mux.Handle("POST /v1/workspaces/{ws}/schedules/{id}/run", a.role(a.scheduleRun, member))
	mux.Handle("GET /v1/workspaces/{ws}/schedules/{id}/firings", a.role(a.scheduleFirings, member))

	mux.Handle("GET /v1/schedules/grant", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		row, err := a.Store.ScheduleGrant(r.Context(), p.Tenant, p.Subject)
		if err != nil {
			return 0, nil, err
		}
		return 200, row.View(), nil
	}, member))
	mux.Handle("POST /v1/schedules/grant", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		if err := a.notErased(r, p); err != nil {
			return 0, nil, err
		}
		out, err := a.Schedules.Grants.Start(r.Context(), p)
		return 200, out, err
	}, member))
	mux.Handle("POST /v1/schedules/grant/finish", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in schedule.Callback
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		if err := a.notErased(r, p); err != nil {
			return 0, nil, err
		}
		row, err := a.Schedules.Grants.Finish(r.Context(), p, in)
		if err != nil {
			return 0, nil, err
		}
		return 200, row.View(), nil
	}, member))
	mux.Handle("DELETE /v1/schedules/grant", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		row, err := a.Schedules.Grants.Stop(r.Context(), p)
		if err != nil {
			return 0, nil, err
		}
		return 200, row.View(), nil
	}, member))
	// the page the identity provider sends the browser back to: the shell, which finishes the consent with the member's own token
	mux.HandleFunc("GET "+schedule.CallbackPath, a.oauthCallbackPage)

	mux.Handle("GET /v1/admin/schedules", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		out, err := a.Store.ScheduleAdminView(r.Context(), p.Tenant)
		return 200, out, err
	}, admin))
	mux.Handle("PUT /v1/admin/schedules/members/{subject}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in struct {
			Held *bool `json:"held"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		if in.Held == nil {
			return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "held is required: true or false")
		}
		out, err := a.Store.HoldSchedules(r.Context(), p.Tenant, r.PathValue("subject"), *in.Held, p.Subject)
		return 200, out, err
	}, admin))
}

// own is the workspace of the path for one who is a member of it. An administrator who is not has no schedules there: a schedule runs with the roles its
// member has in the workspace.
func (a *API) own(r *http.Request, p authorization.Principal) (*postgres.Membership, error) {
	m, err := a.member(r, p)
	if err == nil && !m.Member {
		return nil, transport.Fail(http.StatusForbidden, "FORBIDDEN", "a schedule runs as a member of the workspace, which you are not")
	}
	return m, err
}

// repeated reads the Idempotency-Key and what it stands for. Only hashes are kept: a key may be a text of the caller's.
func repeated(r *http.Request, p authorization.Principal, raw []byte) (idem, request string, err error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(key) > 200 {
		return "", "", transport.Fail(http.StatusUnprocessableEntity, "INVALID", "Idempotency-Key is at most 200 characters")
	}
	hash := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	if key != "" {
		idem = hash(key)
	}
	return idem, hash(r.URL.Path + "\n" + string(raw)), nil
}

func created(body any, replayed bool) (int, any, error) {
	if replayed {
		return http.StatusOK, &withHeaders{body: body, headers: map[string]string{"Idempotent-Replayed": "true"}}, nil
	}
	return http.StatusCreated, body, nil
}

func invalid(message string) error {
	return transport.Fail(http.StatusUnprocessableEntity, "INVALID", message)
}

func checkName(name string) error {
	if !workspace.ValidScheduleName(name) {
		return invalid("name is required: 1 to 80 characters")
	}
	return nil
}

func checkRule(rule *workspace.ScheduleRule) error {
	if err := rule.Check(); err != nil {
		return invalid("rule: " + err.Error())
	}
	return nil
}

// mayRun checks that the action runs on a schedule, that the member may use it, and that it takes the input: as an invocation of theirs would be, and as
// every start asks again.
func (a *API) mayRun(ctx context.Context, p authorization.Principal, m *postgres.Membership, app, action string, input json.RawMessage) error {
	_, contract, err := actions.Open(ctx, a.Store, p.Tenant, m.Workspace.ID, m.Roles, app, action)
	if err != nil {
		return err
	}
	if err := actions.Schedulable(contract, input); err != nil {
		return err
	}
	if err := actions.CheckInput(contract, input); err != nil {
		return err
	}
	if !workspace.StorableJSON(input) { // idp-host would refuse it every time (D92)
		return transport.Fail(http.StatusUnprocessableEntity, "INVALID_INPUT", "the input has a character that no text takes (NUL)")
	}
	return nil
}

func (a *API) scheduleList(r *http.Request, p authorization.Principal) (int, any, error) {
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	out, err := a.Store.ListSchedules(r.Context(), p.Tenant, m.Workspace.ID, p.Subject)
	return 200, workspace.ScheduleList{Schedules: out}, err
}

func (a *API) scheduleCreate(r *http.Request, p authorization.Principal) (int, any, error) {
	raw, err := readBody(r)
	if err != nil {
		return 0, nil, err
	}
	var in struct {
		App    string                 `json:"app"`
		Action string                 `json:"action"`
		Name   string                 `json:"name"`
		Input  json.RawMessage        `json:"input"`
		Rule   workspace.ScheduleRule `json:"rule"`
	}
	if err := decodeRaw(raw, &in); err != nil {
		return 0, nil, err
	}
	m, err := a.own(r, p)
	if err != nil {
		return 0, nil, err
	}
	idem, request, err := repeated(r, p, raw)
	if err != nil {
		return 0, nil, err
	}
	if prior, err := a.Store.PriorSchedule(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, idem, request); err != nil {
		return 0, nil, err
	} else if prior != nil {
		return created(prior, true)
	}
	if err := checkName(in.Name); err != nil {
		return 0, nil, err
	}
	if err := checkRule(&in.Rule); err != nil {
		return 0, nil, err
	}
	if len(in.Input) == 0 {
		in.Input = json.RawMessage(`{}`)
	}
	if err := a.mayRun(r.Context(), p, m, in.App, in.Action, in.Input); err != nil {
		return 0, nil, err
	}
	if err := a.notErased(r, p); err != nil {
		return 0, nil, err
	}
	out, replayed, err := a.Store.CreateSchedule(r.Context(), p.Tenant, postgres.NewSchedule{WorkspaceID: m.Workspace.ID, Subject: p.Subject, App: in.App, Action: in.Action, Name: in.Name,
		Input: in.Input, Rule: in.Rule, Idem: idem, Request: request}, a.Schedules.Limits)
	if err != nil {
		return 0, nil, err
	}
	return created(out, replayed)
}

func (a *API) scheduleGet(r *http.Request, p authorization.Principal) (int, any, error) {
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	out, err := a.Store.GetSchedule(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, r.PathValue("id"))
	return 200, out, err
}

func (a *API) scheduleChange(r *http.Request, p authorization.Principal) (int, any, error) {
	var in struct {
		Name   *string                 `json:"name"`
		Input  json.RawMessage         `json:"input"`
		Rule   *workspace.ScheduleRule `json:"rule"`
		Status *string                 `json:"status"`
	}
	if err := decode(r, &in); err != nil {
		return 0, nil, err
	}
	version, err := ifMatch(r)
	if err != nil {
		return 0, nil, err
	}
	m, err := a.own(r, p)
	if err != nil {
		return 0, nil, err
	}
	ch := postgres.ScheduleChange{Name: in.Name, Rule: in.Rule, Input: in.Input}
	if in.Status != nil {
		if ch.Status = *in.Status; ch.Status != workspace.ScheduleActive && ch.Status != workspace.SchedulePaused {
			return 0, nil, invalid("status must be active or paused")
		}
	}
	if ch.Name == nil && ch.Input == nil && ch.Rule == nil && ch.Status == "" {
		return 0, nil, invalid("nothing to change: give name, input, rule or status")
	}
	if ch.Name != nil {
		if err := checkName(*ch.Name); err != nil {
			return 0, nil, err
		}
	}
	if ch.Rule != nil {
		if err := checkRule(ch.Rule); err != nil {
			return 0, nil, err
		}
	}
	if ch.Input != nil || ch.Status == workspace.ScheduleActive { // what is resumed has to fit the present release, or it would be paused again at its next time
		sc, err := a.Store.GetSchedule(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, r.PathValue("id"))
		if err != nil {
			return 0, nil, err
		}
		input := ch.Input
		if input == nil {
			input = sc.Input
		}
		if err := a.mayRun(r.Context(), p, m, sc.App, sc.Action, input); err != nil {
			return 0, nil, err
		}
	}
	out, err := a.Store.ChangeSchedule(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, r.PathValue("id"), ch, a.Schedules.Limits, version)
	return 200, out, err
}

func (a *API) scheduleDelete(r *http.Request, p authorization.Principal) (int, any, error) {
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusNoContent, nil, a.Store.DeleteSchedule(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, r.PathValue("id"))
}

func (a *API) scheduleRun(r *http.Request, p authorization.Principal) (int, any, error) {
	raw, err := readBody(r)
	if err != nil {
		return 0, nil, err
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := decodeRaw(raw, &struct{}{}); err != nil {
			return 0, nil, err
		}
	}
	m, err := a.own(r, p)
	if err != nil {
		return 0, nil, err
	}
	idem, request, err := repeated(r, p, raw)
	if err != nil {
		return 0, nil, err
	}
	out, replayed, err := a.Store.RunSchedule(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, r.PathValue("id"), idem, request, a.Schedules.Limits)
	if err != nil {
		return 0, nil, err
	}
	if !replayed && a.Schedules.Kick != nil {
		a.Schedules.Kick()
	}
	return created(out, replayed)
}

func (a *API) scheduleFirings(r *http.Request, p authorization.Principal) (int, any, error) {
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	out, err := a.Store.ListFirings(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, r.PathValue("id"), firingsShown)
	return 200, workspace.ScheduleFirings{Firings: out}, err
}

// scheduleMetrics registers what the service says of the scheduled runs, and gives what counts a firing.
func (a *API) scheduleMetrics() func(state, code string) {
	if a.Metrics == nil || a.Schedules == nil {
		return func(string, string) {}
	}
	firings := a.Metrics.Counter("idp_workspace_schedule_firings_total", "Firings of the schedules by the state they came to (running, done, skipped, failed) and why; the code is empty for one that started or succeeded.", "state", "code")
	var mu sync.Mutex
	var last postgres.ScheduleStats
	var at time.Time
	read := func() (postgres.ScheduleStats, bool) { // one reading serves both gauges of a scrape
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) < 2*time.Second {
			return last, true
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		got, err := a.Store.ScheduleStats(ctx)
		if err != nil {
			a.Log.Warn("the schedules could not be measured", "cause", transport.Cause(err))
			return got, false
		}
		last, at = got, time.Now()
		return got, true
	}
	a.Metrics.GaugeFunc("idp_workspace_schedule_lag_seconds", "How long the firing that waits longest has been due without having been started; 0 when none waits.", nil, func() []observability.LabeledValue {
		st, ok := read()
		if !ok {
			return nil
		}
		return []observability.LabeledValue{{Value: st.Lag.Seconds()}}
	})
	a.Metrics.GaugeFunc("idp_workspace_schedule_grants", "Members by the state of their consent to scheduled runs (none, active, refused, revoking).", []string{"state"}, func() []observability.LabeledValue {
		st, ok := read()
		if !ok {
			return nil
		}
		var out []observability.LabeledValue
		for _, s := range workspace.GrantStates {
			out = append(out, observability.LabeledValue{Labels: []string{s}, Value: float64(st.Grants[s])})
		}
		return out
	})
	return func(state, code string) { firings.Inc(state, code) }
}
