// Package api serves the IDP Workspace (ADR-0001): administration of workspaces, members, the app
// registry and installations (/api/v1, ws-admin); the member's workspace (/v1: apps, inbox, work
// context, action invocation); and the producers' inbox interface (/v1/.../inbox/items, ws-producer).
package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"idp-workspace/adapters/identity"
	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/apptoken"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/canonical"
	"idp-workspace/internal/connections"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/erase"
	"idp-workspace/internal/observability"
	"idp-workspace/internal/runs"
	"idp-workspace/internal/schema"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// MaxBody bounds request bodies.
const MaxBody = 1 << 20

// Verifier authenticates bearer tokens.
type Verifier interface {
	Verify(ctx context.Context, token string) (authorization.Principal, error)
}

// API serves the workspace.
type API struct {
	Store      *postgres.Store
	Auth       Verifier
	Dispatcher *dispatch.Dispatcher
	// CMI is idp-cmi as the member's own memory store (D21); nil = "my memory" is not configured.
	CMI *dispatch.Downstream
	// Runs relays the results of host.run actions into the inbox (D11); nil = not followed.
	Runs *runs.Follower
	// RecoverAsk is how often an open inbox stream asks for a round over the member's lost run items (D73); default 15 s. How often a round starts is
	// for Runs.Recovery to say.
	RecoverAsk time.Duration
	// WebDir holds the built web shell (D9); "" = the API only.
	WebDir string
	// DevMode tells the shell to offer development sign-in.
	DevMode bool
	// OIDC is the sign-in the shell performs (D14); nil = development tokens only.
	OIDC *ShellOIDC
	// AppTokens signs the tokens apps' backends receive (D15); nil = identity.token unavailable.
	AppTokens *apptoken.Signer
	// Connections is the connected services (D30); nil = off: no routes, no page, nothing in /v1/me.
	Connections *connections.Service
	// Schedules is the scheduled runs (D129 to D132); nil = off: no routes, no page, false in /v1/me.
	Schedules *Schedules
	// CountFiring counts a firing of a schedule for /metrics; Handler sets it.
	CountFiring func(state, code string)
	// Erase is the worker of the deletion jobs and the subject erasures (H6, D37); nil = the deletion and erasure routes answer 503 NOT_CONFIGURED.
	Erase *erase.Worker
	// Files keeps members' files and signs runs' tickets for them (D23).
	Files   FileConfig
	Log     *slog.Logger
	Metrics *observability.Metrics
	Version string

	invocations *observability.CounterVec
	routes      []string
}

type ctxKey int

const principalKey ctxKey = 1

func principalOf(r *http.Request) authorization.Principal {
	p, _ := r.Context().Value(principalKey).(authorization.Principal)
	return p
}

var open = map[string]bool{"/healthz": true, "/readyz": true, "/version": true}

// isAPI reports whether a path belongs to the authenticated API; everything else is the web shell's
// static files (D9), which carry no data.
func isAPI(path string) bool {
	return strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/v1/")
}

func (a *API) authenticate(mux *routeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if open[r.URL.Path] || !isAPI(r.URL.Path) {
			mux.ServeHTTP(w, r)
			return
		}
		// D97: a request refused here is counted and traced under the route it asked for. The mux is asked for the pattern only: the handler it returns
		// with it is not called.
		refuse := func(pb *transport.Problem) {
			_, r.Pattern = mux.Handler(r)
			transport.WriteProblem(w, pb)
		}
		tok, err := identity.Bearer(r)
		if err != nil {
			w.Header().Set("WWW-Authenticate", "Bearer")
			refuse(transport.Fail(http.StatusUnauthorized, "UNAUTHENTICATED", "bearer token required"))
			return
		}
		p, err := a.Auth.Verify(r.Context(), tok)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			refuse(transport.Fail(http.StatusUnauthorized, "UNAUTHENTICATED", "invalid token"))
			return
		}
		// H6: a token that holds only ws-eraser reaches the erasure routes and nothing else, whatever a route checks (a route added without a
		// role check fails closed)
		if eraserOnly(p) && r.URL.Path != "/api/v1/erasures" && !strings.HasPrefix(r.URL.Path, "/api/v1/erasures/") {
			refuse(transport.Fail(http.StatusForbidden, "FORBIDDEN", "this credential is for erasures only"))
			return
		}
		in := r.WithContext(context.WithValue(r.Context(), principalKey, p))
		defer func() { r.Pattern = in.Pattern }() // D96: the mux notes the route on the copy; the count and the span outside are named after it
		mux.ServeHTTP(w, in)
	})
}

type handler func(r *http.Request, p authorization.Principal) (int, any, error)

type withHeaders struct {
	body    any
	headers map[string]string
}

// role requires one of the roles; an administrator passes every role check (but not the roles of
// an action contract, which belong to the workspace: D4).
func (a *API) role(h handler, roles ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r)
		ok := p.Has(authorization.RoleAdmin)
		for _, role := range roles {
			ok = ok || p.Has(role)
		}
		if !ok {
			transport.WriteProblem(w, transport.Fail(http.StatusForbidden, "FORBIDDEN", "role "+roles[0]+" required"))
			return
		}
		status, body, err := h(r, p)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		if wh, ok := body.(*withHeaders); ok {
			for k, v := range wh.headers {
				w.Header().Set(k, v)
			}
			body = wh.body
		}
		if body == nil {
			w.WriteHeader(status)
			return
		}
		transport.WriteJSON(w, status, body)
	}
}

func (a *API) writeError(w http.ResponseWriter, r *http.Request, err error) {
	route := cmp.Or(r.Pattern, "unmatched") // as in /metrics; never the path, which holds ids of members, runs and files (D104)
	var se *postgres.Error
	var pb *transport.Problem
	switch {
	case errors.As(err, &pb):
	case errors.As(err, &se):
		status := map[string]int{"NOT_FOUND": 404, "CONFLICT": 409, "FORBIDDEN": 403, "INVALID": 422, "QUOTA": 409, "TICKET_SPENT": 409, "TICKET_ENDED": 401, "GONE": 410, "NOT_CONFIGURED": 503,
			"SUBJECT_ERASED": 409, "SCHEDULES_HELD": 409, "SCHEDULE_LIMIT": 409, "SCHEDULE_NO_GRANT": 409, "SCHEDULE_RUNNING": 409}[se.Code]
		if status == 0 {
			status = 500
		}
		pb = transport.Fail(status, se.Code, se.Message)
	default:
		a.Log.Error("request failed", "method", r.Method, "route", route, "error", transport.Cause(err), "trace", observability.TraceID(r.Context()))
		pb = transport.Fail(http.StatusInternalServerError, "INTERNAL", "internal error")
	}
	if pb.Cause != nil { // D80: the caller is told what failed, the log where and why
		a.Log.Warn("a call to another system failed", "method", r.Method, "route", route, "code", pb.Code, "cause", transport.Cause(pb.Cause), "trace", observability.TraceID(r.Context()))
	}
	transport.WriteProblem(w, pb)
}

func readBody(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, MaxBody))
	if err != nil {
		return nil, transport.Fail(http.StatusBadRequest, "BAD_REQUEST", "body unreadable: "+err.Error())
	}
	return raw, nil
}

func decodeRaw(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return transport.Fail(http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body: "+err.Error())
	}
	return nil
}

func decode(r *http.Request, v any) error {
	raw, err := readBody(r)
	if err != nil {
		return err
	}
	return decodeRaw(raw, v)
}

// ifMatch reads a positive expected revision from If-Match; 0 when absent.
func ifMatch(r *http.Request) (int, error) {
	v := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "If-Match must be a positive revision")
	}
	return n, nil
}

// member resolves the workspace of the path and requires the caller to be a member of it
// (administrators pass). Not a member = 404, so workspace names do not leak.
func (a *API) member(r *http.Request, p authorization.Principal) (*postgres.Membership, error) {
	m, err := a.Store.MembershipOf(r.Context(), p.Tenant, r.PathValue("ws"), p.Subject)
	if err != nil {
		return nil, err
	}
	if !m.Member && !p.Has(authorization.RoleAdmin) {
		return nil, transport.Fail(http.StatusNotFound, "NOT_FOUND", "workspace not found")
	}
	return m, nil
}

// workspaceOf resolves the workspace of the path without a membership check (administration, producers).
func (a *API) workspaceOf(r *http.Request, p authorization.Principal) (*workspace.Workspace, error) {
	return a.Store.GetWorkspace(r.Context(), p.Tenant, r.PathValue("ws"))
}

// Handler returns the routes behind authentication.
func (a *API) Handler() http.Handler {
	if a.Log == nil {
		a.Log = slog.Default()
	}
	a.Files.defaults()
	a.registerMetrics()
	mux := &routeMux{ServeMux: http.NewServeMux(), patterns: &a.routes}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := a.Store.Pool.Ping(ctx); err != nil {
			transport.WriteProblem(w, transport.Fail(http.StatusServiceUnavailable, "NOT_READY", "database unreachable"))
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		transport.WriteJSON(w, 200, map[string]any{"service": "idp-workspace", "version": a.Version})
	})
	admin, member, producer := authorization.RoleAdmin, authorization.RoleMember, authorization.RoleProducer

	// ---- administration (D1, D2) ----
	mux.Handle("POST /api/v1/workspaces", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		out, err := a.Store.CreateWorkspace(r.Context(), p.Tenant, in.Name, in.DisplayName, p.Subject)
		return http.StatusCreated, out, err
	}, admin))
	mux.Handle("GET /api/v1/workspaces/{ws}/members", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		out, err := a.Store.ListMembers(r.Context(), p.Tenant, w.ID)
		return 200, map[string]any{"members": out}, err
	}, admin))
	mux.Handle("PUT /api/v1/workspaces/{ws}/members/{subject}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in struct {
			Roles []string `json:"roles"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		out, err := a.Store.PutMember(r.Context(), p.Tenant, w.ID, r.PathValue("subject"), in.Roles, p.Subject)
		return 200, out, err
	}, admin))
	mux.Handle("DELETE /api/v1/workspaces/{ws}/members/{subject}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusNoContent, nil, a.Store.RemoveMember(r.Context(), p.Tenant, w.ID, r.PathValue("subject"), p.Subject)
	}, admin))
	mux.Handle("POST /api/v1/apps", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		raw, err := readBody(r)
		if err != nil {
			return 0, nil, err
		}
		m, canon, digest, err := parseManifest(raw)
		if err != nil {
			return 0, nil, err
		}
		out, created, err := a.Store.PublishRelease(r.Context(), p.Tenant, *m, canon, digest, p.Subject)
		if err != nil {
			return 0, nil, err
		}
		if created {
			return http.StatusCreated, out, nil
		}
		return http.StatusOK, out, nil
	}, admin))
	mux.Handle("GET /api/v1/apps", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		out, err := a.Store.ListReleases(r.Context(), p.Tenant, r.URL.Query().Get("name"))
		return 200, map[string]any{"releases": out}, err
	}, admin))
	mux.Handle("GET /api/v1/apps/{name}/{version}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		out, err := a.Store.GetRelease(r.Context(), p.Tenant, r.PathValue("name"), r.PathValue("version"))
		return 200, out, err
	}, admin))
	mux.Handle("POST /api/v1/apps/{name}/{version}/revoke", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in struct {
			Reason string `json:"reason"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		out, err := a.Store.RevokeRelease(r.Context(), p.Tenant, r.PathValue("name"), r.PathValue("version"), in.Reason, p.Subject)
		return 200, out, err
	}, admin))
	mux.Handle("PUT /api/v1/workspaces/{ws}/installations/{app}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in struct {
			Version string          `json:"version"`
			Config  json.RawMessage `json:"config"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		expected, err := ifMatch(r)
		if err != nil {
			return 0, nil, err
		}
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		rel, err := a.Store.GetRelease(r.Context(), p.Tenant, r.PathValue("app"), in.Version)
		if err != nil {
			return 0, nil, err
		}
		if len(bytes.TrimSpace(in.Config)) == 0 || string(bytes.TrimSpace(in.Config)) == "null" {
			in.Config = json.RawMessage(`{}`)
		}
		if rel.Manifest.Config != nil { // D2: configuration errors surface at install time
			s, err := schema.Compile(rel.Manifest.Config.Schema)
			if err != nil {
				return 0, nil, transport.Fail(http.StatusConflict, "INVALID_MANIFEST", "config schema: "+err.Error())
			}
			if err := schema.Validate(s, in.Config); err != nil {
				return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID_CONFIG", err.Error())
			}
		} else if string(bytes.TrimSpace(in.Config)) != "{}" {
			return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID_CONFIG", "the app declares no configuration")
		}
		if in.Config, err = canonical.Canonical(in.Config); err != nil { // as a manifest is: what jsonb refuses becomes U+FFFD, but for the NUL
			return 0, nil, err
		}
		if !workspace.StorableJSON(in.Config) {
			return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID_CONFIG", "a text of the configuration holds a NUL character")
		}
		out, created, err := a.Store.Install(r.Context(), p.Tenant, w.ID, r.PathValue("app"), in.Version, in.Config, p.Subject, expected)
		if err != nil {
			return 0, nil, err
		}
		if created {
			return http.StatusCreated, out, nil
		}
		return http.StatusOK, out, nil
	}, admin))
	mux.Handle("DELETE /api/v1/workspaces/{ws}/installations/{app}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusNoContent, nil, a.Store.Uninstall(r.Context(), p.Tenant, w.ID, r.PathValue("app"), p.Subject)
	}, admin))
	mux.Handle("GET /api/v1/workspaces/{ws}/invocations", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out, err := a.Store.ListInvocations(r.Context(), p.Tenant, w.ID, r.URL.Query().Get("subject"), limit)
		return 200, map[string]any{"invocations": out}, err
	}, admin))
	mux.Handle("GET /api/v1/workspaces/{ws}/installations", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		out, err := a.Store.ListInstallations(r.Context(), p.Tenant, w.ID)
		return 200, map[string]any{"installations": out}, err
	}, admin))
	mux.Handle("GET /api/v1/audit", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out, err := a.Store.ListAudit(r.Context(), p.Tenant, limit)
		return 200, map[string]any{"events": out}, err
	}, admin))

	// ---- the member's workspace (D1, D3, D5) ----
	// who the token says the caller is: a hint for the shell's navigation (the server decides every call)
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r)
		roles := p.Roles
		if roles == nil {
			roles = []string{}
		}
		// memory: the workspace has a CMI target, so the shell shows the "my memory" page (no probe request that would 404)
		transport.WriteJSON(w, 200, map[string]any{"subject": p.Subject, "tenant": p.Tenant, "roles": roles, "memory": a.CMI != nil, "knowledge": a.CMI != nil, "connections": a.Connections != nil,
			"schedules": a.Schedules != nil})
	})
	mux.Handle("GET /v1/me/memory", a.role(a.memoryList, member))
	mux.Handle("GET /v1/me/memory/export", a.role(a.memoryExport, member))
	mux.Handle("DELETE /v1/me/memory/{id}", a.role(a.memoryDeleteOne, member))
	mux.Handle("DELETE /v1/me/memory", a.role(a.memoryDeleteAll, member))
	a.knowledgeRoutes(mux) // the knowledge pages (D35): like "my memory", not under a workspace
	mux.Handle("GET /v1/workspaces", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		out, err := a.Store.ListWorkspaces(r.Context(), p.Tenant, p.Subject, p.Has(authorization.RoleAdmin))
		return 200, map[string]any{"workspaces": out}, err
	}, member))
	mux.Handle("GET /v1/workspaces/{ws}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		return 200, map[string]any{"workspace": m.Workspace, "roles": m.Roles, "member": m.Member}, nil
	}, member))
	mux.Handle("GET /v1/workspaces/{ws}/apps", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		ins, err := a.Store.ListInstallations(r.Context(), p.Tenant, m.Workspace.ID)
		if err != nil {
			return 0, nil, err
		}
		type app struct {
			Installation workspace.Installation `json:"installation"`
			Manifest     workspace.Manifest     `json:"manifest"`
			Digest       string                 `json:"digest"`
			Origin       string                 `json:"origin,omitempty"`
		}
		out := []app{}
		for _, in := range ins {
			if in.ReleaseStatus != "published" {
				continue // a revoked release is not offered (D2)
			}
			rel, err := a.Store.GetRelease(r.Context(), p.Tenant, in.App, in.Version)
			if err != nil {
				return 0, nil, err
			}
			x := app{Installation: in, Manifest: rel.Manifest, Digest: rel.Digest}
			if rel.Manifest.Entry != nil {
				x.Origin = rel.Manifest.Entry.Origin()
			}
			out = append(out, x)
		}
		return 200, map[string]any{"apps": out}, nil
	}, member))
	mux.Handle("GET /v1/workspaces/{ws}/inbox", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		status := q.Get("status")
		if status != "" && status != "all" && status != workspace.ItemOpen && status != workspace.ItemResolved && status != workspace.ItemWithdrawn {
			return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "status must be open, resolved, withdrawn or all")
		}
		out, err := a.Store.ListInbox(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, m.Roles, postgres.InboxQuery{Status: status, Kind: q.Get("kind"), Archived: q.Get("archived") == "true", Limit: limit})
		if err == nil {
			a.recoverRuns(p, m.Workspace.ID)
		}
		return 200, map[string]any{"items": out}, err
	}, member))
	mux.Handle("GET /v1/workspaces/{ws}/inbox/{id}", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		out, err := a.Store.GetItem(r.Context(), p.Tenant, m.Workspace.ID, r.PathValue("id"), p.Subject, m.Roles)
		return 200, out, err
	}, member))
	mux.Handle("POST /v1/workspaces/{ws}/inbox/{id}/marks", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in struct {
			Read     *bool `json:"read"`
			Archived *bool `json:"archived"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		out, err := a.Store.MarkItem(r.Context(), p.Tenant, m.Workspace.ID, r.PathValue("id"), p.Subject, m.Roles, in.Read, in.Archived)
		return 200, out, err
	}, member))
	mux.Handle("GET /v1/workspaces/{ws}/context", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		out, err := a.Store.GetContext(r.Context(), p.Tenant, m.Workspace.ID, p.Subject)
		return 200, out, err
	}, member))
	mux.Handle("PUT /v1/workspaces/{ws}/context", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in workspace.WorkContext
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		expected := -1 // unconditional unless If-Match names a version (0 = must not exist yet)
		if v := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "If-Match must be a version number")
			}
			expected = n
		}
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		if in.ItemID != "" {
			if _, err := a.Store.GetItem(r.Context(), p.Tenant, m.Workspace.ID, in.ItemID, p.Subject, m.Roles); err != nil {
				return 0, nil, err
			}
		}
		out, err := a.Store.SetContext(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, in, expected)
		return 200, out, err
	}, member))
	mux.Handle("GET /v1/workspaces/{ws}/invocations", a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
		m, err := a.member(r, p)
		if err != nil {
			return 0, nil, err
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out, err := a.Store.ListInvocations(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, limit)
		return 200, map[string]any{"invocations": out}, err
	}, member))
	mux.Handle("POST /v1/workspaces/{ws}/actions/invoke", a.role(a.invoke, member))
	a.fileRoutes(mux)
	mux.HandleFunc("GET /v1/workspaces/{ws}/inbox/stream", a.inboxStream)

	// ---- conversations with the agents (D22): the member's own runs and threads, relayed to idp-host ----
	mux.Handle("GET /v1/workspaces/{ws}/conversations", a.role(a.conversations, member))
	mux.Handle("GET /v1/workspaces/{ws}/runs/{run}", a.role(a.runGet, member))
	mux.HandleFunc("GET /v1/workspaces/{ws}/runs/{run}/events", a.runEvents)
	mux.Handle("GET /v1/workspaces/{ws}/runs/{run}/tool-calls", a.role(a.runToolCalls, member))
	mux.Handle("POST /v1/workspaces/{ws}/runs/{run}/tool-calls/{call}/decide", a.role(a.runDecide, member))
	mux.Handle("POST /v1/workspaces/{ws}/runs/{run}/tool-calls/{call}/answer", a.role(a.runAnswer, member))
	mux.Handle("POST /v1/workspaces/{ws}/runs/{run}/cancel", a.role(a.runCancel, member))
	mux.Handle("POST /v1/workspaces/{ws}/runs/{run}/messages", a.role(a.runMessage, member))
	mux.Handle("POST /v1/workspaces/{ws}/runs/{run}/surface/refresh", a.role(a.surfaceRefresh, member))
	mux.Handle("GET /v1/workspaces/{ws}/runs/{run}/surface", a.role(a.surfaceGet, member))
	mux.Handle("GET /v1/workspaces/{ws}/threads/{thread}/messages", a.role(a.threadMessages, member))
	mux.Handle("GET /v1/workspaces/{ws}/threads/{thread}/runs", a.role(a.threadRuns, member))

	// ---- producers (D3) ----
	// D74: a producer is named by its subject, so nobody may be called what the workspace calls itself; an administrator passes the role check and is
	// refused here too
	produces := func(h handler) http.HandlerFunc {
		return a.role(func(r *http.Request, p authorization.Principal) (int, any, error) {
			if p.Subject == runs.Producer {
				return 0, nil, transport.Fail(http.StatusForbidden, "FORBIDDEN", "the producer name "+runs.Producer+" is reserved for the workspace itself")
			}
			return h(r, p)
		}, producer)
	}
	mux.Handle("POST /v1/workspaces/{ws}/inbox/items", produces(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in postgres.ItemInput
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		out, created, err := a.Store.PutItem(r.Context(), p.Tenant, w.ID, p.Subject, in)
		if err != nil {
			return 0, nil, err
		}
		if created {
			return http.StatusCreated, out, nil
		}
		return http.StatusOK, out, nil
	}))
	mux.Handle("POST /v1/workspaces/{ws}/inbox/close", produces(func(r *http.Request, p authorization.Principal) (int, any, error) {
		var in struct {
			ItemID      string `json:"itemId"`
			ExternalRef string `json:"externalRef"`
			Status      string `json:"status"`
			Outcome     string `json:"outcome"`
			Note        string `json:"note"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		if (in.ItemID == "") == (in.ExternalRef == "") {
			return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "give itemId or externalRef")
		}
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		ref, byExternal := in.ItemID, false
		if in.ExternalRef != "" {
			ref, byExternal = in.ExternalRef, true
		}
		out, err := a.Store.CloseItem(r.Context(), p.Tenant, w.ID, p.Subject, ref, byExternal, in.Status, in.Outcome, in.Note)
		return 200, out, err
	}))
	mux.Handle("GET /v1/workspaces/{ws}/inbox/produced", produces(func(r *http.Request, p authorization.Principal) (int, any, error) {
		w, err := a.workspaceOf(r, p)
		if err != nil {
			return 0, nil, err
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		status := r.URL.Query().Get("status")
		if status == "" {
			status = "all"
		}
		out, err := a.Store.ListInbox(r.Context(), p.Tenant, w.ID, p.Subject, nil, postgres.InboxQuery{Status: status, Archived: true, Limit: limit, Producer: p.Subject})
		return 200, map[string]any{"items": out}, err
	}))
	mux.HandleFunc("GET /shell-config.json", func(w http.ResponseWriter, _ *http.Request) {
		cfg := map[string]any{"devMode": a.DevMode, "version": a.Version}
		if a.OIDC != nil {
			cfg["oidc"] = a.OIDC
		}
		transport.WriteJSON(w, 200, cfg)
	})
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		if a.AppTokens == nil {
			http.NotFound(w, nil)
			return
		}
		w.Header().Set("Content-Type", "application/jwk-set+json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write(a.AppTokens.JWKS())
	})
	mux.Handle("POST /v1/workspaces/{ws}/apps/{app}/token", a.role(a.appToken, member))
	a.connectionRoutes(mux)
	a.scheduleRoutes(mux)
	a.eraseRoutes(mux)
	mux.HandleFunc("GET /", a.web)
	h := a.authenticate(mux)
	if a.Metrics != nil {
		h = observability.HTTPMetrics(a.Metrics, "idp_workspace", h) // inside the tracing, so that both read the pattern authenticate notes
	}
	return h
}

// registerMetrics: what the service says of itself besides its requests (ADR-0001 D97 to D99).
func (a *API) registerMetrics() {
	a.CountFiring = a.scheduleMetrics()
	if a.Metrics == nil {
		return
	}
	a.invocations = a.Metrics.Counter("idp_workspace_invocations_total", "Action invocations by target kind, recorded status, and outcome: succeeded, refused (the target or the workspace said no), unavailable (no answer, or a 5xx), internal (the workspace failed before it called the target) or credential (it had none to call the target with).", "target", "status", "outcome")
	one := func(v float64, labels ...string) []observability.LabeledValue {
		return []observability.LabeledValue{{Labels: labels, Value: v}}
	}
	a.Metrics.GaugeFunc("idp_workspace_info", "1, labelled with the version that runs.", []string{"version"}, func() []observability.LabeledValue { return one(1, a.Version) })
	if a.Store != nil {
		a.Metrics.GaugeFunc("idp_workspace_db_up", "1 when the database answers, 0 when it does not.", nil, func() []observability.LabeledValue {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if a.Store.Pool.Ping(ctx) != nil {
				return one(0)
			}
			return one(1)
		})
	}
}

// parseManifest decodes and checks a manifest, returning it with its canonical form and digest.
func parseManifest(raw []byte) (*workspace.Manifest, []byte, string, error) {
	var m workspace.Manifest
	if err := decodeRaw(raw, &m); err != nil {
		return nil, nil, "", err
	}
	if m.Capabilities == nil {
		m.Capabilities = []string{}
	}
	if m.Actions == nil {
		m.Actions = []workspace.ActionContract{}
	}
	if err := m.Validate(); err != nil {
		return nil, nil, "", transport.Fail(http.StatusUnprocessableEntity, "INVALID_MANIFEST", err.Error())
	}
	for _, act := range m.Actions {
		if _, err := schema.Compile(act.Input); err != nil {
			return nil, nil, "", transport.Fail(http.StatusUnprocessableEntity, "INVALID_MANIFEST", "action "+act.Name+" input: "+err.Error())
		}
		if act.Schedulable && schema.NeedsFile(act.Input) { // D132: a scheduled run has no files, so nobody could ever schedule it
			return nil, nil, "", transport.Fail(http.StatusUnprocessableEntity, "INVALID_MANIFEST", "action "+act.Name+": schedulable needs an input that can be given without a file")
		}
	}
	if m.Config != nil {
		if _, err := schema.Compile(m.Config.Schema); err != nil {
			return nil, nil, "", transport.Fail(http.StatusUnprocessableEntity, "INVALID_MANIFEST", "config schema: "+err.Error())
		}
	}
	canon, err := canonical.Canonical(m)
	if err != nil {
		return nil, nil, "", err
	}
	if !workspace.StorableJSON(canon) { // D92: every text of the manifest, those of its schemas too
		return nil, nil, "", transport.Fail(http.StatusUnprocessableEntity, "INVALID_MANIFEST", "a text of the manifest holds a NUL character")
	}
	sum := sha256.Sum256(canon)
	return &m, canon, "sha256:" + hex.EncodeToString(sum[:]), nil
}

// routeMux is the mux that remembers the patterns registered on it, so that a test can walk the real route list.
type routeMux struct {
	*http.ServeMux
	patterns *[]string
}

func (m *routeMux) Handle(pattern string, h http.Handler) {
	*m.patterns = append(*m.patterns, pattern)
	m.ServeMux.Handle(pattern, h)
}

func (m *routeMux) HandleFunc(pattern string, f func(http.ResponseWriter, *http.Request)) {
	*m.patterns = append(*m.patterns, pattern)
	m.ServeMux.HandleFunc(pattern, f)
}

// Routes are the patterns of the authenticated API and the shell, as Handler registered them (call it after Handler).
func (a *API) Routes() []string { return append([]string(nil), a.routes...) }

// eraserOnly: the token holds ws-eraser and no other role the workspace grants anything to. Roles it does not know (an identity provider's
// default realm roles) do not count.
func eraserOnly(p authorization.Principal) bool {
	return p.Has(authorization.RoleEraser) && !p.Has(authorization.RoleAdmin) && !p.Has(authorization.RoleMember) && !p.Has(authorization.RoleProducer)
}
