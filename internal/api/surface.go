package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"idp-workspace/internal/actions"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// The refresh of a surface's data and the member's own parameter (platform docs/adr/surface-refresh-design.md 2.4; ADR-0001 D53, D54). idp-host does
// the work in one synchronous call and keeps the last result; the workspace checks the member again, writes the request anew and relays it. It
// leaves no invocation, no inbox item and no change to the conversation list.

const (
	surfaceRefreshTimeout = 50 * time.Second // idp-host gives itself 45 s; the server's own write timeout is 60 s
	surfaceSetBytes       = 4 << 10          // as idp-host's
	surfaceSetPaths       = 16
	maxSafeInteger        = 1<<53 - 1
)

var (
	surfacePath    = regexp.MustCompile(`^/[A-Za-z0-9_/-]{1,64}$`)
	integerLiteral = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`) // 30.0 and 3e1 are not integers here, nor at idp-host
)

// decodeSurfaceSet reads {"set": {path: integer or null}} and nothing else: no other key, none twice, nothing after it. What it returns is what is
// sent, so no byte of the caller's reaches idp-host; the refusal repeats nothing of the body.
func decodeSurfaceSet(body io.Reader) (*workspace.SurfaceRefresh, error) {
	refused := func(why string) (*workspace.SurfaceRefresh, error) {
		return nil, transport.Fail(http.StatusUnprocessableEntity, "surface.set_invalid", "the values cannot be set on this view ("+why+")")
	}
	raw, err := transport.ReadBounded(body, surfaceSetBytes)
	if err != nil || !json.Valid(raw) {
		return refused("body")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	next := func() json.Token { t, _ := dec.Token(); return t } // the text is valid JSON: only its end is an error, and that is a nil
	if next() != json.Delim('{') || next() != "set" || next() != json.Delim('{') {
		return refused("body")
	}
	out := &workspace.SurfaceRefresh{Set: map[string]*int64{}}
	for dec.More() {
		path, _ := next().(string)
		if _, twice := out.Set[path]; twice || !surfacePath.MatchString(path) || len(out.Set) == surfaceSetPaths {
			return refused("path")
		}
		switch v := next().(type) {
		case nil:
			out.Set[path] = nil
		case json.Number:
			n, err := strconv.ParseInt(v.String(), 10, 64)
			if err != nil || !integerLiteral.MatchString(v.String()) || n > maxSafeInteger || n < -maxSafeInteger {
				return refused("value")
			}
			out.Set[path] = &n
		default:
			return refused("value")
		}
	}
	if next(); next() != json.Delim('}') {
		return refused("body")
	}
	return out, nil
}

// surfaceRefresh asks idp-host for new data. It pulls data for the member through the app, so it passes invoke's gates again, for the app and the
// action the run was started with: a withdrawn app, a lost role or an approved erasure ends it here.
func (a *API) surfaceRefresh(r *http.Request, p authorization.Principal) (int, any, error) {
	run := r.PathValue("run")
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	started, err := a.owned(r, p, m, "id", run)
	if err != nil {
		return 0, nil, err
	}
	if _, _, err := actions.Open(r.Context(), a.Store, p.Tenant, m.Workspace.ID, m.Roles, started.App, started.Action); err != nil {
		return 0, nil, err
	}
	if err := a.notErased(r, p); err != nil {
		return 0, nil, err
	}
	in, err := decodeSurfaceSet(r.Body)
	if err != nil {
		return 0, nil, err
	}
	ds, err := a.hostTarget()
	if err != nil {
		return 0, nil, err
	}
	status, out, err := relaySurface(r.Context(), ds, p, http.MethodPost, run, in)
	said := "ok"
	if pb := new(transport.Problem); errors.As(err, &pb) {
		said = pb.Code
	}
	a.Log.Info("surface refresh relayed", "run", run, "subject", p.Subject, "outcome", said)
	return status, out, err
}

// surfaceGet reads the last refresh idp-host keeps. Nothing new is fetched, so it follows the rule of the run's events: the member's own run, no gates.
// idp-host's 404 for a run that is the member's own means that nothing is stored: 204, an answer and not a failure.
func (a *API) surfaceGet(r *http.Request, p authorization.Principal) (int, any, error) {
	run := r.PathValue("run")
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		return 0, nil, err
	}
	status, out, err := relaySurface(r.Context(), ds, p, http.MethodGet, run, nil)
	if pb := new(transport.Problem); errors.As(err, &pb) && pb.Status == http.StatusNotFound {
		return http.StatusNoContent, nil, nil
	}
	return status, out, err
}

// relaySurface sends one of the two requests about a run's surface.
func relaySurface(ctx context.Context, ds *dispatch.Downstream, p authorization.Principal, method, run string, body *workspace.SurfaceRefresh) (int, json.RawMessage, error) {
	path := "/v1/runs/" + url.PathEscape(run) + "/surface"
	if method == http.MethodGet {
		return relayWithin(ctx, ds, p, method, path, nil, relayTimeout(ds), surfaceProblem)
	}
	return relayWithin(ctx, ds, p, method, path+"/refresh", body, surfaceRefreshTimeout, surfaceProblem)
}

// surfaceProblem is hostProblem, except that a 5xx which names its code keeps it and its status: the page tells the member that the data could not be
// fetched. The message stays the workspace's. And a credential idp-host does not take has idp-host's own word for that, not FORBIDDEN, which here is a gate's.
func surfaceProblem(status int, answer []byte) error {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if status >= 500 && json.Unmarshal(answer, &e) == nil && workspace.RelayedCode(e.Error.Code, status) == e.Error.Code {
		return transport.Fail(status, e.Error.Code, "idp-host failed ("+strconv.Itoa(status)+")")
	}
	if status == http.StatusUnauthorized {
		return transport.Fail(http.StatusForbidden, "DELEGATION_REFUSED", "idp-host did not accept the workspace's credential for you")
	}
	return hostProblem(status, answer)
}
