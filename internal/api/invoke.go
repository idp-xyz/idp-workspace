package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/canonical"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/observability"
	"idp-workspace/internal/schema"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// invocationStatus maps the code of a recorded failure to the HTTP status of the answer. A replay is answered from the record by the same table, so it
// has the status of the first answer as long as the table is the same: an INTERNAL recorded before D103 was answered 502 and is replayed as 500.
var invocationStatus = map[string]int{
	"INVALID_INPUT":      http.StatusUnprocessableEntity,
	"TARGET_REJECTED":    http.StatusConflict,
	"TARGET_UNAVAILABLE": http.StatusBadGateway,
	"TARGET_UNSUPPORTED": http.StatusBadGateway,
	"INTERNAL":           http.StatusInternalServerError, // the workspace failed before it called the target (D103)
}

// invoke runs an action (ADR-0001 D4): the member, the installed and still published app release,
// the contract's roles, the inbox item it is taken from (open, offering this action), the input
// schema, then the target. Every forwarded attempt is recorded; Idempotency-Key makes a retry return
// the recorded invocation instead of acting twice.
var threadIDRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// maxAttachments is how many files one action may name (idp-host takes at most 10 per run).
const maxAttachments = 10

// keepWithin bounds what is written after an action was taken: the run's item and the invocation.
const keepWithin = 10 * time.Second

func (a *API) invoke(r *http.Request, p authorization.Principal) (int, any, error) {
	raw, err := readBody(r)
	if err != nil {
		return 0, nil, err
	}
	var in struct {
		App    string          `json:"app"`
		Action string          `json:"action"`
		Input  json.RawMessage `json:"input"`
		ItemID string          `json:"itemId"`
		// ThreadID continues an idp-host conversation: the run joins that thread instead of starting a new one (the
		// result of an earlier host.run names it). Optional, only host.run uses it.
		ThreadID string `json:"threadId"`
	}
	if err := decodeRaw(raw, &in); err != nil {
		return 0, nil, err
	}
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(key) > 200 {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "Idempotency-Key is at most 200 characters")
	}
	sum := sha256.Sum256(append([]byte(r.URL.Path+"\n"), raw...))
	requestHash := hex.EncodeToString(sum[:])
	if prior, hash, err := a.Store.PriorInvocation(r.Context(), p.Tenant, p.Subject, key); err != nil {
		return 0, nil, err
	} else if prior != nil {
		if hash != requestHash {
			return 0, nil, transport.Fail(http.StatusConflict, "CONFLICT", "Idempotency-Key "+key+" was used for a different request")
		}
		return a.answer(prior, true)
	}

	inst, contract, err := a.actionOpen(r, p, m, in.App, in.Action)
	if err != nil {
		return 0, nil, err
	}
	input := in.Input
	if len(bytes.TrimSpace(input)) == 0 || string(bytes.TrimSpace(input)) == "null" {
		input = json.RawMessage(`{}`)
	}
	var item *workspace.InboxItem
	if in.ItemID != "" {
		if item, err = a.Store.GetItem(r.Context(), p.Tenant, m.Workspace.ID, in.ItemID, p.Subject, m.Roles); err != nil {
			return 0, nil, err
		}
		if item.Status != workspace.ItemOpen {
			return 0, nil, transport.Fail(http.StatusConflict, "ITEM_CLOSED", "the item is "+item.Status)
		}
		var offered *workspace.ItemAction
		for i := range item.Actions {
			if item.Actions[i].App == in.App && item.Actions[i].Action == in.Action {
				offered = &item.Actions[i]
			}
		}
		if offered == nil {
			return 0, nil, transport.Fail(http.StatusConflict, "ACTION_NOT_OFFERED", "the item does not offer "+in.App+"/"+in.Action)
		}
		if input, err = merge(offered.Input, input); err != nil {
			return 0, nil, err
		}
	}
	s, err := schema.Compile(contract.Input)
	if err != nil {
		return 0, nil, transport.Fail(http.StatusConflict, "INVALID_MANIFEST", err.Error())
	}
	if err := schema.Validate(s, input); err != nil {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID_INPUT", err.Error())
	}
	// D23: the files the input names must be the member's own, in this workspace
	var attached []workspace.MemberFile
	refs := schema.FileRefs(contract.Input, input)
	if len(refs) > maxAttachments {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID_INPUT", fmt.Sprintf("at most %d files can be attached", maxAttachments))
	}
	for _, ref := range refs {
		f, _, err := a.Store.GetFile(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, ref, false)
		if err != nil {
			return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID_INPUT", "file "+ref+" is not one of your files in this workspace")
		}
		attached = append(attached, *f)
	}
	if in.ThreadID != "" && !threadIDRE.MatchString(in.ThreadID) {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "threadId must be 1-64 characters of letters, digits, '_', '-' or '.'")
	}
	wctx, err := a.Store.GetContext(r.Context(), p.Tenant, m.Workspace.ID, p.Subject)
	if err != nil {
		return 0, nil, err
	}
	// H6: nothing continues a conversation the member deleted (idp-host would refuse with 410 too), and nobody starts anything once their erasure is approved
	if thread := firstNonEmpty(in.ThreadID, wctxThread(wctx)); thread != "" {
		if gone, err := a.Store.Gone(r.Context(), p.Tenant, p.Subject, "threadId", thread); err != nil {
			return 0, nil, err
		} else if gone {
			return 0, nil, transport.Fail(http.StatusGone, "GONE", "this conversation was deleted")
		}
	}
	if err := a.notErased(r, p); err != nil {
		return 0, nil, err
	}
	if in.ThreadID != "" { // this call's thread, without touching the stored work context
		c := workspace.WorkContext{WorkspaceID: m.Workspace.ID, Subject: p.Subject}
		if wctx != nil {
			c = *wctx
		}
		c.Thread = in.ThreadID
		wctx = &c
	}
	canon, err := canonical.Canonical(input)
	if err != nil {
		return 0, nil, err
	}
	digest := sha256.Sum256(canon)
	v := workspace.Invocation{ID: postgres.NewUUID(), WorkspaceID: m.Workspace.ID, Subject: p.Subject, App: inst.App, AppVersion: inst.Version, Action: contract.Name,
		InputDigest: "sha256:" + hex.EncodeToString(digest[:]), Target: contract.Target}
	if item != nil {
		v.ItemID = item.ID
	}
	if a.Dispatcher == nil {
		a.Dispatcher = &dispatch.Dispatcher{}
	}
	earlier := a.earlierImages(r.Context(), p, m.Workspace.ID, contract.Target.Kind, wctx, v.ID)
	result, f := a.Dispatcher.Dispatch(r.Context(), dispatch.Request{InvocationID: v.ID, Principal: p, Workspace: m.Workspace, App: inst.App, AppVersion: inst.Version,
		Action: *contract, Input: input, Item: item, Context: wctx, Files: attached, FileFields: schema.FileFields(contract.Input), Earlier: earlier})
	kctx := r.Context()
	if f != nil {
		v.Status, v.Error = workspace.InvocationFailed, &workspace.Problem{Code: f.Code, Message: f.Message}
		if f.Cause != nil { // D80: the record and the answer say what failed, the log where and why
			a.Log.Warn("an action was not taken by its target", "invocation", v.ID, "target", contract.Target.Kind, "code", f.Code, "outcome", f.Outcome(), "cause", transport.Cause(f.Cause), "trace", observability.TraceID(r.Context()))
		}
	} else {
		v.Status, v.Result = workspace.InvocationSucceeded, result
		// D89: the target has acted; what the workspace keeps of it does not depend on the page still waiting for the answer
		var done context.CancelFunc
		kctx, done = context.WithTimeout(context.WithoutCancel(r.Context()), keepWithin)
		defer done()
		for i, f := range attached { // D41: what was sent with the run, in the order of idp.host/attachments (dispatch.fileOptions)
			v.Files = append(v.Files, workspace.RunFile{Position: i + 1, FileID: f.ID, Name: f.Name, MediaType: f.MediaType})
		}
		if contract.Target.Kind == workspace.TargetHostRun && a.Runs != nil {
			a.follow(kctx, p, m.Workspace.ID, contract.Title, result, wctx)
		}
	}
	if a.invocations != nil {
		a.invocations.Inc(contract.Target.Kind, v.Status, f.Outcome())
	}
	out, replayed, err := a.Store.RecordInvocation(kctx, p.Tenant, v, key, requestHash)
	if err != nil {
		return 0, nil, err
	}
	return a.answer(out, replayed)
}

const (
	maxEarlierImages    = 4               // idp.telos.host 1.23.0 takes at most this many; idp-host shows two and keeps the others for the ones it cannot show
	earlierImagesWithin = 2 * time.Second // the lookup is a help: it does not hold the question up
)

// earlierImages are the images of the conversation that the run about to start may show again (D101): the member's own, that earlier runs of this
// conversation were sent. None without the switch, for another kind of target or for a conversation that is only starting. A lookup that fails is
// logged and gives none: the question is asked all the same, and the assistant reads that there was a picture, as it did before.
func (a *API) earlierImages(ctx context.Context, p authorization.Principal, workspaceID, target string, wctx *workspace.WorkContext, invocation string) []workspace.MemberFile {
	thread := wctxThread(wctx)
	if a.Dispatcher == nil || !a.Dispatcher.EarlierImages || !a.Dispatcher.FileView || a.Dispatcher.Tickets == nil || target != workspace.TargetHostRun || thread == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, earlierImagesWithin)
	defer cancel()
	out, err := a.Store.EarlierImages(ctx, p.Tenant, workspaceID, p.Subject, thread, maxEarlierImages)
	if err != nil {
		a.Log.Warn("the earlier images of the conversation could not be looked up: the run is started without them", "invocation", invocation, "error", err, "trace", observability.TraceID(ctx))
		return nil
	}
	return out
}

// actionOpen is what lets the member use an app's action now: the app is installed here, its installed release is still published, and it has the
// action, whose roles the member holds. invoke asks it before it starts anything, and a surface's refresh before it pulls data (D53).
func (a *API) actionOpen(r *http.Request, p authorization.Principal, m *postgres.Membership, app, action string) (*workspace.Installation, *workspace.ActionContract, error) {
	inst, err := a.Store.GetInstallation(r.Context(), p.Tenant, m.Workspace.ID, app)
	if err != nil {
		return nil, nil, transport.Fail(http.StatusNotFound, "APP_NOT_INSTALLED", app+" is not installed in this workspace")
	}
	if inst.ReleaseStatus != "published" {
		return nil, nil, transport.Fail(http.StatusConflict, "APP_REVOKED", app+" "+inst.Version+" is revoked")
	}
	rel, err := a.Store.GetRelease(r.Context(), p.Tenant, inst.App, inst.Version)
	if err != nil {
		return nil, nil, err
	}
	contract, ok := rel.Manifest.Action(action)
	if !ok {
		return nil, nil, transport.Fail(http.StatusNotFound, "ACTION_NOT_FOUND", app+" "+inst.Version+" has no action "+action)
	}
	if len(contract.Roles) > 0 && !overlaps(contract.Roles, m.Roles) {
		return nil, nil, transport.Fail(http.StatusForbidden, "FORBIDDEN", "action "+action+" needs one of the workspace roles "+strings.Join(contract.Roles, ", "))
	}
	return inst, contract, nil
}

// notErased refuses a member whose erasure was approved: they start nothing and pull nothing more.
func (a *API) notErased(r *http.Request, p authorization.Principal) error {
	erased, err := a.Store.SubjectErased(r.Context(), p.Tenant, p.Subject)
	if err == nil && erased {
		return transport.Fail(http.StatusConflict, "SUBJECT_ERASED", "an erasure of this subject was approved")
	}
	return err
}

// answer is the response for an invocation: 201 when it succeeded, the mapped error status with the
// invocation attached when it failed; a replay says so.
func (a *API) answer(v *workspace.Invocation, replayed bool) (int, any, error) {
	status, body := http.StatusCreated, any(v)
	if v.Status == workspace.InvocationFailed && v.Error != nil {
		status = invocationStatus[v.Error.Code]
		if status == 0 {
			status = http.StatusBadGateway
		}
		body = map[string]any{"error": v.Error, "invocation": v}
	}
	if replayed {
		if status == http.StatusCreated {
			status = http.StatusOK
		}
		return status, &withHeaders{body: body, headers: map[string]string{"Idempotent-Replayed": "true"}}, nil
	}
	return status, body, nil
}

// merge lays the member's input over an item's preset input (top-level fields; the member's win).
func merge(preset, input json.RawMessage) (json.RawMessage, error) {
	if len(preset) == 0 {
		return input, nil
	}
	var base, over map[string]any
	if err := json.Unmarshal(preset, &base); err != nil {
		return nil, transport.Fail(http.StatusConflict, "INVALID_ITEM", "the item's preset input is not an object")
	}
	if err := json.Unmarshal(input, &over); err != nil {
		return nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID_INPUT", "input must be an object")
	}
	for k, v := range over {
		base[k] = v
	}
	return json.Marshal(base)
}

func overlaps(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func wctxThread(c *workspace.WorkContext) string {
	if c == nil {
		return ""
	}
	return c.Thread
}
