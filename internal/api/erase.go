package api

import (
	"net/http"
	"strings"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/observability"
	"idp-workspace/internal/transport"
)

// Deleting a conversation and erasing a subject (H6, ADR-0001 D37). The member deletes their own conversation through the workspace: it
// answers 202 with the job's progress, and a durable job (internal/erase) does the rest. The erasure of a subject is the platform's unified
// erasure API (POST /api/v1/erasures, approve, status) with its own role, ws-eraser.

func (a *API) eraseRoutes(mux *routeMux) {
	member, eraser := authorization.RoleMember, authorization.RoleEraser
	mux.Handle("DELETE /v1/workspaces/{ws}/conversations/{thread}", a.role(a.conversationDelete, member))
	mux.Handle("GET /v1/workspaces/{ws}/conversations/{thread}/deletion", a.role(a.conversationDeletion, member))
	mux.Handle("POST /api/v1/erasures", a.strictRole(a.erasureRequest, eraser))
	mux.Handle("POST /api/v1/erasures/{id}/approve", a.strictRole(a.erasureApprove, eraser))
	mux.Handle("GET /api/v1/erasures", a.role(a.erasureList, eraser))
	mux.Handle("GET /api/v1/erasures/{id}", a.role(a.erasureGet, eraser))
}

// strictRole requires the role itself: an administrator does not pass it by being one.
func (a *API) strictRole(h handler, role string) http.HandlerFunc {
	inner := a.role(h, role)
	return func(w http.ResponseWriter, r *http.Request) {
		if !principalOf(r).Has(role) {
			transport.WriteProblem(w, transport.Fail(http.StatusForbidden, "FORBIDDEN", "role "+role+" required"))
			return
		}
		inner(w, r)
	}
}

func (a *API) needErase() error {
	if a.Erase == nil || a.Erase.Eraser == nil {
		return transport.Fail(http.StatusServiceUnavailable, "NOT_CONFIGURED", "deletion and erasure are not configured")
	}
	return nil
}

// adoptDeletions hands the member's waiting deletion jobs the credential of this request (see internal/erase).
func (a *API) adoptDeletions(r *http.Request, p authorization.Principal) {
	if a.Erase == nil || a.Dispatcher == nil || a.Dispatcher.Host == nil {
		return
	}
	a.Erase.Adopt(r.Context(), p.Tenant, p.Subject, func() (string, error) { return a.Dispatcher.Host.Bearer(p) })
}

// conversationDelete is DELETE /v1/workspaces/{ws}/conversations/{thread}: the member deletes a conversation they started from this
// workspace (404 for anything else, whoever's it is). 202 with the progress; asking again for a conversation already being deleted (or
// deleted) returns the job as it is, 200.
func (a *API) conversationDelete(r *http.Request, p authorization.Principal) (int, any, error) {
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	thread := r.PathValue("thread")
	if !hostID.MatchString(thread) {
		return 0, nil, transport.Fail(http.StatusNotFound, "NOT_FOUND", "no such conversation in this workspace")
	}
	if err := a.needErase(); err != nil {
		return 0, nil, err
	}
	if d, err := a.Erase.Eraser.GetDeletion(r.Context(), p.Tenant, p.Subject, thread); err == nil {
		a.adoptDeletions(r, p)
		return http.StatusOK, d.View(), nil
	} else if !isNotFound(err) {
		return 0, nil, err
	}
	if _, err := a.Store.InvocationByResult(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, "threadId", thread); err != nil {
		if isNotFound(err) {
			return 0, nil, transport.Fail(http.StatusNotFound, "NOT_FOUND", "no such conversation in this workspace")
		}
		return 0, nil, err
	}
	ds, err := a.hostTarget()
	if err != nil {
		return 0, nil, err
	}
	// the credential the job calls idp-host with: the member's own (taken now, sealed for the job); a static service credential of the
	// workspace is not the member's and is not stored: the job uses it when it runs
	token := ""
	if ds.Auth != dispatch.AuthStatic {
		if token, err = ds.Bearer(p); err != nil {
			return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "no credential for idp-host: "+err.Error()).Because(err)
		}
	}
	job, created, err := a.Erase.Eraser.CreateDeletion(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, thread, token)
	if err != nil {
		return 0, nil, err
	}
	a.Erase.Hold(job.ID, token)
	a.Erase.Kick()
	a.Log.Info("conversation deletion requested", "job", job.ID, "created", created, "trace", observability.TraceID(r.Context()))
	if created {
		return http.StatusAccepted, job.View(), nil
	}
	return http.StatusOK, job.View(), nil
}

// conversationDeletion is the progress of the member's deletion of a conversation; 404 when they asked for none.
func (a *API) conversationDeletion(r *http.Request, p authorization.Principal) (int, any, error) {
	if _, err := a.member(r, p); err != nil {
		return 0, nil, err
	}
	if err := a.needErase(); err != nil {
		return 0, nil, err
	}
	d, err := a.Erase.Eraser.GetDeletion(r.Context(), p.Tenant, p.Subject, r.PathValue("thread"))
	if err != nil {
		return 0, nil, err
	}
	if d.Status != "done" {
		a.adoptDeletions(r, p)
	}
	return 200, d.View(), nil
}

func isNotFound(err error) bool {
	se, ok := err.(*postgres.Error)
	return ok && se.Code == "NOT_FOUND"
}

// erasureRequest is POST /api/v1/erasures {subject, reason}: 201 for a new erasure, 200 for the one that exists for the subject (or for the
// Idempotency-Key). It takes effect when another eraser approves it; the requester cannot be the subject (409).
func (a *API) erasureRequest(r *http.Request, p authorization.Principal) (int, any, error) {
	var in struct {
		Subject string `json:"subject"`
		Reason  string `json:"reason"`
	}
	if err := decode(r, &in); err != nil {
		return 0, nil, err
	}
	if err := a.needErase(); err != nil {
		return 0, nil, err
	}
	out, created, err := a.Erase.Eraser.RequestErasure(r.Context(), p.Tenant, in.Subject, in.Reason, p.Subject, strings.TrimSpace(r.Header.Get("Idempotency-Key")))
	if err != nil {
		return 0, nil, err
	}
	if created {
		return http.StatusCreated, out, nil
	}
	return http.StatusOK, out, nil
}

func (a *API) erasureApprove(r *http.Request, p authorization.Principal) (int, any, error) {
	if err := a.needErase(); err != nil {
		return 0, nil, err
	}
	out, err := a.Erase.Eraser.ApproveErasure(r.Context(), p.Tenant, r.PathValue("id"), p.Subject)
	if err != nil {
		return 0, nil, err
	}
	a.Erase.Kick()
	return http.StatusOK, out, nil
}

func (a *API) erasureGet(r *http.Request, p authorization.Principal) (int, any, error) {
	if err := a.needErase(); err != nil {
		return 0, nil, err
	}
	out, err := a.Erase.Eraser.GetErasure(r.Context(), p.Tenant, r.PathValue("id"))
	return 200, out, err
}

func (a *API) erasureList(r *http.Request, p authorization.Principal) (int, any, error) {
	if err := a.needErase(); err != nil {
		return 0, nil, err
	}
	out, err := a.Erase.Eraser.ListErasures(r.Context(), p.Tenant, 0)
	return 200, map[string]any{"erasures": out}, err
}
