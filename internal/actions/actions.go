// Package actions checks that a member may use an app's action now, and that what they put into it fits. Whoever starts an action asks it: the member's own
// request (ADR-0001 D4), a surface's refresh (D53), and a schedule every time it is due (D131).
package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/canonical"
	"idp-workspace/internal/schema"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// Store is the part of the store it reads.
type Store interface {
	GetInstallation(ctx context.Context, tenant, workspaceID, app string) (*workspace.Installation, error)
	GetRelease(ctx context.Context, tenant, name, version string) (*workspace.Release, error)
}

// Open is what lets a member with these workspace roles use an app's action now: the app is installed here, its installed release is still published, and
// it has the action, whose roles the member holds.
func Open(ctx context.Context, s Store, tenant, workspaceID string, roles []string, app, action string) (*workspace.Installation, *workspace.ActionContract, error) {
	inst, err := s.GetInstallation(ctx, tenant, workspaceID, app)
	if err != nil {
		gone := transport.Fail(http.StatusNotFound, "APP_NOT_INSTALLED", app+" is not installed in this workspace")
		var se *postgres.Error
		if !errors.As(err, &se) { // the database did not say so: a caller who has time asks again
			gone = gone.Because(err)
		}
		return nil, nil, gone
	}
	if inst.ReleaseStatus != "published" {
		return nil, nil, transport.Fail(http.StatusConflict, "APP_REVOKED", app+" "+inst.Version+" is revoked")
	}
	rel, err := s.GetRelease(ctx, tenant, inst.App, inst.Version)
	if err != nil {
		return nil, nil, err
	}
	contract, ok := rel.Manifest.Action(action)
	if !ok {
		return nil, nil, transport.Fail(http.StatusNotFound, "ACTION_NOT_FOUND", app+" "+inst.Version+" has no action "+action)
	}
	if len(contract.Roles) > 0 && !slices.ContainsFunc(contract.Roles, func(r string) bool { return slices.Contains(roles, r) }) {
		return nil, nil, transport.Fail(http.StatusForbidden, "FORBIDDEN", "action "+action+" needs one of the workspace roles "+strings.Join(contract.Roles, ", "))
	}
	return inst, contract, nil
}

// CheckInput validates an input against the action's schema.
func CheckInput(contract *workspace.ActionContract, input json.RawMessage) error {
	s, err := schema.Compile(contract.Input)
	if err != nil {
		return transport.Fail(http.StatusConflict, "INVALID_MANIFEST", err.Error())
	}
	if err := schema.Validate(s, input); err != nil {
		return transport.Fail(http.StatusUnprocessableEntity, "INVALID_INPUT", err.Error())
	}
	return nil
}

// Schedulable refuses an action that may not run on its own (D132), and an input that names files: they expire before the schedule does.
func Schedulable(contract *workspace.ActionContract, input json.RawMessage) error {
	if !contract.Schedulable || contract.Target.Kind != workspace.TargetHostRun {
		return transport.Fail(http.StatusConflict, "NOT_SCHEDULABLE", "action "+contract.Name+" does not run on a schedule")
	}
	if len(schema.FileRefs(contract.Input, input)) > 0 {
		return transport.Fail(http.StatusUnprocessableEntity, "INVALID_INPUT", "a scheduled run takes no files")
	}
	return nil
}

// Digest is what an invocation keeps of its input.
func Digest(input json.RawMessage) (string, error) {
	canon, err := canonical.Canonical(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
