// Package dispatch forwards an invoked action to the system that owns its decision (ADR-0001 D4):
// an AgentRun on idp-host, an approval decision on idp-eer, or the app's own backend (a signed
// webhook). It never decides anything itself; it reports what the target answered.
package dispatch

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/files"
	"idp-workspace/internal/workspace"
)

// Credential modes for a downstream system.
const (
	AuthForward = "forward" // the caller's own token (the identity provider issues it for the downstream audience too)
	AuthStatic  = "static"  // a service token from a file
)

// DialTimeout is how long a connection to a downstream may take to open (D87): an address that drops packets is given up then, whatever time the call
// itself has.
const DialTimeout = 5 * time.Second

// DefaultHostCreateTimeout: idp-host bounds the outside calls of a creation at 20 s (its D329) and waits at most 5 s for the tenant's turn; this server
// has 60 s to answer the page.
const DefaultHostCreateTimeout = 30 * time.Second

// Downstream is one configured system.
type Downstream struct {
	// Name is what a caller is told the system is called (D80); its address is for the log.
	Name     string
	Endpoint string // https://host:port (no trailing slash)
	HTTP     *http.Client
	Auth     string
	Token    func() (string, error) // static mode; what its error says is told to callers (transport.Hide)
	Exchange *Exchanger             // exchange mode
	Timeout  time.Duration
}

// Bearer is the credential this downstream is called with on behalf of p. Its error may be told to a caller (D80): it names no file and no address,
// which are for transport.Cause.
func (d *Downstream) Bearer(p authorization.Principal) (string, error) { return d.bearer(p) }

// name is what a caller is told the system is called.
func (d *Downstream) name() string {
	if d.Name == "" {
		return "the target system"
	}
	return d.Name
}

// The failures of a call to d that never got an answer. What is said names the system; why, with the address or the file, is the cause.
func (d *Downstream) noCredential(err error) *Failure {
	return failure("TARGET_UNAVAILABLE", 0, "no credential for %s: %v", d.name(), err).because(err).ofCredential()
}
func (d *Downstream) noRequest(err error) *Failure {
	return failure("TARGET_UNAVAILABLE", 0, "the workspace could not reach %s", d.name()).because(err)
}
func (d *Downstream) unreachable(err error) *Failure {
	return failure("TARGET_UNAVAILABLE", 0, "%s unreachable", d.name()).because(err)
}

func (d *Downstream) bearer(p authorization.Principal) (string, error) {
	switch d.Auth {
	case AuthExchange:
		if d.Exchange == nil {
			return "", errors.New("no token exchange configured")
		}
		if p.Offline {
			return d.Exchange.Plain(context.Background(), p.Token)
		}
		return d.Exchange.Exchange(context.Background(), p.Token)
	case AuthStatic:
		if d.Token == nil {
			return "", errors.New("no service token configured")
		}
		return d.Token()
	default:
		if p.Token == "" {
			return "", errors.New("the caller's token is not available to forward")
		}
		return p.Token, nil
	}
}

// Dispatcher holds the configured targets; a nil target makes actions of that kind fail with
// TARGET_UNAVAILABLE.
type Dispatcher struct {
	Host *Downstream
	// HostCreateTimeout is how long the one request that creates a run may take (D87); 0 = DefaultHostCreateTimeout. Every other call to idp-host has
	// Host.Timeout.
	HostCreateTimeout time.Duration
	Log               *slog.Logger // where a run found after its creation went unanswered is noted; nil = slog.Default()
	EER               *Downstream
	// EERTenant is the tenant id idp-eer expects in request bodies (its own mapping, not the
	// workspace's tenant).
	EERTenant string
	// WebhookSecret signs webhook bodies; WebhookHTTP sends them.
	WebhookSecret []byte
	WebhookHTTP   *http.Client
	Now           func() time.Time
	// Tickets signs a host.run's file tickets (D23): read tickets for the member's attached files and a write ticket that
	// lets the run deliver up to DeliverFiles files of DeliverBytes each. nil = runs get no files.
	Tickets      *files.Ticketer
	DeliverFiles int
	DeliverBytes int64
	// FileView: attachments that are png or jpeg also get a view ticket, for idp-host to show the image to a model that can
	// see (D40; IDP_WORKSPACE_FILE_VIEW=on). Off, the options are what they were before.
	FileView bool
	// EarlierImages: a run of a conversation is also told which images of its earlier runs it may show again, each with a view ticket of its own (D101;
	// IDP_WORKSPACE_FILE_VIEW_EARLIER=on). It needs FileView. A switch of its own, off by default: an idp-host that does not know the option (before
	// idp.telos.host 1.23.0) refuses the whole request, and every question in a conversation with an image would fail.
	EarlierImages bool
}

// Request is one action to forward.
type Request struct {
	InvocationID string
	Principal    authorization.Principal
	Workspace    workspace.Workspace
	App          string
	AppVersion   string
	Action       workspace.ActionContract
	Input        json.RawMessage // validated against the action's input schema
	Item         *workspace.InboxItem
	Context      *workspace.WorkContext
	// Files are the member's files the input names (D23), in order; FileFields the input fields that name them.
	Files      []workspace.MemberFile
	FileFields map[string]bool
	// Earlier are images of the member's that earlier runs of this conversation were sent, newest first (D101). They are sent on only with EarlierImages.
	Earlier []workspace.MemberFile
	// Thread is the conversation of a run a schedule starts (D131); it goes before the work context's. Unattended says that nobody is there for the run
	// (idp.host/unattended, idp.telos.host 1.28.0): an idp-host that does not know the option refuses the request.
	Thread     string
	Unattended bool
}

// Failure is a dispatch that did not succeed: a stable code and a safe message.
type Failure struct {
	Code    string
	Message string
	Status  int // the downstream HTTP status, 0 when it was not reached
	// Cause is why, for the log and for nobody else: it may name an address or a file (transport.Cause). Never a token, never a body.
	Cause error
	// given is the downstream's own code, as far as it is one.
	given string
	// said is the downstream's own message. It is never told: it is compared with sentences the workspace knows.
	said string
	// credential: there was nothing to call the target with, so the target was not called (D103). It is for Outcome; the code and the text do not say it.
	credential bool
}

func (f *Failure) Error() string { return f.Code + ": " + f.Message }

// Given is the code the downstream gave for its refusal; "" when it gave none, or was not reached.
func (f *Failure) Given() string { return f.given }

// How a dispatch ended, for the metric and the log (ADR-0001 D99, D103): these five values and no more. It is not recorded and not told to a member.
const (
	OutcomeSucceeded   = "succeeded"
	OutcomeRefused     = "refused"     // the target said no, or the workspace could not put the action to it (TARGET_UNSUPPORTED, INVALID_INPUT)
	OutcomeUnavailable = "unavailable" // the target gave no answer, or a 5xx; an app's own 5xx too, though it is recorded as TARGET_REJECTED
	// The target was not called:
	OutcomeInternal   = "internal"   // the workspace itself failed: its key did not sign a run's file ticket (INTERNAL, answered 500)
	OutcomeCredential = "credential" // no credential to call it with: the identity provider, a credential's file, the webhook secret (TARGET_UNAVAILABLE)
)

// Outcomes are the values Outcome returns.
var Outcomes = []string{OutcomeSucceeded, OutcomeRefused, OutcomeUnavailable, OutcomeInternal, OutcomeCredential}

// Outcome tells a refusal from an outage, and both from what failed before the target was called; nil is a success.
func (f *Failure) Outcome() string {
	switch {
	case f == nil:
		return OutcomeSucceeded
	case f.Code == "INTERNAL":
		return OutcomeInternal
	case f.credential:
		return OutcomeCredential
	case f.Code == "TARGET_UNAVAILABLE", f.Status >= 500:
		return OutcomeUnavailable
	}
	return OutcomeRefused
}

func failure(code string, status int, format string, a ...any) *Failure {
	return &Failure{Code: code, Status: status, Message: fmt.Sprintf(format, a...)}
}

// because adds why, for the log.
func (f *Failure) because(err error) *Failure {
	f.Cause = err
	return f
}

// ofCredential marks a failure as one for want of a credential (OutcomeCredential).
func (f *Failure) ofCredential() *Failure {
	f.credential = true
	return f
}

// Dispatch forwards the action and returns the target's reference.
func (d *Dispatcher) Dispatch(ctx context.Context, r Request) (json.RawMessage, *Failure) {
	switch r.Action.Target.Kind {
	case workspace.TargetHostRun:
		return d.startRun(ctx, r)
	case workspace.TargetEERDecision:
		return d.eerDecision(ctx, r)
	case workspace.TargetWebhook:
		return d.webhook(ctx, r)
	}
	return nil, failure("TARGET_UNSUPPORTED", 0, "target kind %q", r.Action.Target.Kind)
}

func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// hostRun is what the workspace reads of idp-host's AgentRun (idp.telos.host; pinned in
// tests/contracts/idp.telos.host and checked by TestHostContractPin).
type hostRun struct {
	RunID    string `json:"runId"`
	ThreadID string `json:"threadId"`
	Status   string `json:"status"`
}

// hostRun starts an AgentRun: the input becomes the user message, the work context's entities and
// the action's identity go in as AG-UI context. The invocation id is the run id and the
// idempotency key, so a retried invocation does not start a second run.
func (d *Dispatcher) startRun(ctx context.Context, r Request) (json.RawMessage, *Failure) {
	if d.Host == nil {
		return nil, failure("TARGET_UNAVAILABLE", 0, "no idp-host is configured")
	}
	message := string(r.Input)
	var in map[string]any
	if json.Unmarshal(r.Input, &in) == nil {
		if m, ok := in["message"].(string); ok {
			only := true // the message, and at most the files it comes with (D23)
			for k := range in {
				only = only && (k == "message" || r.FileFields[k])
			}
			if only {
				message = m
			}
		}
	}
	runID := RunIDOf(r.InvocationID)
	props, f := d.fileOptions(r, runID)
	if f != nil {
		return nil, f
	}
	ctxEntries := []map[string]string{{"description": "idp.workspace/action", "value": r.App + "/" + r.Action.Name + " in workspace " + r.Workspace.Name}}
	threadID := ""
	if r.Context != nil {
		if len(r.Context.Entities) > 0 {
			b, _ := json.Marshal(r.Context.Entities)
			ctxEntries = append(ctxEntries, map[string]string{"description": "idp.workspace/entities", "value": string(b)})
		}
		threadID = r.Context.Thread
	}
	threadID = cmp.Or(r.Thread, threadID)
	if r.Unattended {
		if props == nil {
			props = map[string]any{}
		}
		props["idp.host/unattended"] = true
	}
	if r.Item != nil {
		b, _ := json.Marshal(map[string]any{"itemId": r.Item.ID, "ref": r.Item.Ref, "title": r.Item.Title})
		ctxEntries = append(ctxEntries, map[string]string{"description": "idp.workspace/item", "value": string(b)})
	}
	body := map[string]any{
		"threadId": threadID, "runId": runID,
		"messages": []map[string]any{{"id": "msg_" + runID, "role": "user", "content": message}},
		"tools":    []any{}, "context": ctxEntries,
	}
	if props != nil {
		body["forwardedProps"] = props
	}
	token, err := d.Host.bearer(r.Principal)
	if err != nil {
		return nil, d.Host.noCredential(err)
	}
	var out hostRun
	var sent atomic.Bool
	status, f := d.Host.send(ctx, token, d.createTimeout(), http.MethodPost, "/v1/agents/"+url.PathEscape(r.Action.Target.Agent)+"/runs", runID, body, &out, &sent)
	if f != nil && sent.Load() && (f.Status < 300 || f.Status >= 500) { // no answer, none that can be read, or the answer of something that failed: the run may exist (D88)
		if made, st := d.madeRun(ctx, token, runID); made != nil {
			d.log().Warn("idp-host made a run and did not say so; it was found by its id", "run", runID, "code", f.Code, "status", f.Status)
			out, status, f = *made, st, nil
		}
	}
	if f != nil {
		if f.Status == http.StatusConflict && f.said == threadBusy { // D90
			f.Message += ": " + threadBusy
		}
		return nil, f
	}
	return out.result(status), nil
}

func (r hostRun) result(status int) json.RawMessage {
	res, _ := json.Marshal(map[string]any{"system": "host", "kind": "run", "id": r.RunID, "threadId": r.ThreadID, "status": r.Status, "httpStatus": status})
	return res
}

// threadBusy is what idp-host says when the conversation's last run has not ended. Its code, CONFLICT, is also that of a conversation of another agent,
// and the page has to tell them apart. A host that says it in other words is told as before, by the code alone.
const threadBusy = "a run is still in progress on this thread"

func (d *Dispatcher) createTimeout() time.Duration {
	if d.HostCreateTimeout > 0 {
		return d.HostCreateTimeout
	}
	return DefaultHostCreateTimeout
}

func (d *Dispatcher) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}

const (
	madeRunWithin = 5 * time.Second // both questions of madeRun together
	madeRunAgain  = time.Second     // between them: the creation may be at its commit
)

// madeRun asks idp-host for the run that a creation without a usable answer may have made (D88): its id is the invocation's, so there is nothing to
// guess. It asks a second time when the first answer is that there is none. The member's browser may be gone: the questions do not end with ctx.
func (d *Dispatcher) madeRun(ctx context.Context, token, runID string) (*hostRun, int) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), madeRunWithin)
	defer cancel()
	for again := false; ; again = true {
		var out hostRun
		status, f := d.Host.send(ctx, token, madeRunWithin, http.MethodGet, "/v1/runs/"+runID, "", nil, &out, nil)
		if f == nil && out.RunID == runID {
			return &out, status
		}
		if status != http.StatusNotFound || again {
			return nil, status
		}
		select {
		case <-time.After(madeRunAgain):
		case <-ctx.Done():
			return nil, status
		}
	}
}

// fileOptions are the run's file options for idp-host (idp.telos.host 1.11.0 RunOptions, D23, D28): each attached file with a
// read ticket, and a write ticket for what the run delivers. Without a ticketer a run gets no files, and an input that
// attaches some is refused.
func (d *Dispatcher) fileOptions(r Request, runID string) (map[string]any, *Failure) {
	if d.Tickets == nil {
		if len(r.Files) > 0 {
			return nil, failure("TARGET_UNSUPPORTED", 0, "this workspace does not give files to agent runs")
		}
		return nil, nil
	}
	p := r.Principal
	caller := p.TokenSubject // what idp-sandbox sees as the caller of the run's tool calls
	if caller == "" {
		caller = p.Subject
	}
	props := map[string]any{}
	var atts []map[string]any
	highest := "" // the level of what this run reads is the level of what it delivers (D28)
	for _, f := range r.Files {
		t, err := d.Tickets.Read(p.Tenant, caller, p.Subject, f.ID, runID)
		if err != nil {
			return nil, failure("INTERNAL", 0, "the file ticket could not be made").because(err)
		}
		att := map[string]any{"ref": f.ID, "name": f.Name, "mediaType": f.MediaType, "size": f.Size, "sha256": f.SHA256, "ticket": t}
		// idp-host decides with the level whether a release that may use an external model gets the file (idp-host D43).
		// internal is what an absent level means, so it is left out: a host that does not know the field yet (contract
		// 1.8.0) still takes such files, and refuses the request for any file classified higher instead of ignoring the level.
		if f.Sensitivity != "" && f.Sensitivity != "internal" {
			att["sensitivity"] = f.Sensitivity
		}
		if d.FileView && (f.MediaType == "image/png" || f.MediaType == "image/jpeg") {
			v, err := d.Tickets.View(p.Tenant, caller, p.Subject, f.ID, runID, f.Sensitivity)
			if err != nil {
				return nil, failure("INTERNAL", 0, "the file ticket could not be made").because(err)
			}
			att["viewTicket"] = v
		}
		highest = files.HigherSensitivity(highest, f.Sensitivity)
		atts = append(atts, att)
	}
	if len(atts) > 0 {
		props["idp.host/attachments"] = atts
	}
	if d.FileView && d.EarlierImages { // D101: a reference and a ticket each; what the file is, idp-host has from the run that was sent it
		var earlier []map[string]any
		for _, f := range r.Earlier {
			v, err := d.Tickets.View(p.Tenant, caller, p.Subject, f.ID, runID, f.Sensitivity)
			if err != nil { // a picture of before is a help, never a condition
				d.log().Warn("an earlier image is not offered: its view ticket could not be made", "run", runID, "file", f.ID, "cause", err.Error())
				continue
			}
			highest = files.HigherSensitivity(highest, f.Sensitivity) // the run may look at it again, so what it delivers is classified like it (D28)
			earlier = append(earlier, map[string]any{"ref": f.ID, "viewTicket": v})
		}
		if len(earlier) > 0 {
			props["idp.host/earlierImages"] = earlier
		}
	}
	n, size := d.DeliverFiles, d.DeliverBytes
	if n <= 0 {
		n = 10
	}
	if size <= 0 {
		size = 25 << 20
	}
	w, err := d.Tickets.Write(p.Tenant, caller, p.Subject, r.Workspace.ID, runID, n, size, highest)
	if err != nil {
		return nil, failure("INTERNAL", 0, "the file ticket could not be made").because(err)
	}
	props["idp.host/delivery"] = map[string]any{"ticket": w}
	return props, nil
}

// eerDecision decides a T2 approval of an execution: approve -> approved, reject -> rejected. The
// execution is the item's ref (system eer, kind execution) or the input's executionId; the actor is
// the caller's subject (idp-eer checks it against its own mapping of the token).
func (d *Dispatcher) eerDecision(ctx context.Context, r Request) (json.RawMessage, *Failure) {
	if d.EER == nil {
		return nil, failure("TARGET_UNAVAILABLE", 0, "no idp-eer is configured")
	}
	execution := ""
	if r.Item != nil && r.Item.Ref.System == "eer" && r.Item.Ref.Kind == "execution" {
		execution = r.Item.Ref.ID
	}
	var in struct {
		ExecutionID string `json:"executionId"`
	}
	_ = json.Unmarshal(r.Input, &in)
	if execution == "" {
		execution = in.ExecutionID
	} else if in.ExecutionID != "" && in.ExecutionID != execution {
		return nil, failure("INVALID_INPUT", 0, "executionId %s does not match the item's execution %s", in.ExecutionID, execution)
	}
	if execution == "" {
		return nil, failure("INVALID_INPUT", 0, "an eer.decision needs an inbox item about an execution or an executionId")
	}
	decision := map[string]string{"approve": "approved", "reject": "rejected"}[r.Action.Target.Decision]
	body := map[string]string{"tenant_id": d.EERTenant, "decision": decision, "actor_id": r.Principal.Subject}
	var out struct {
		Decision string `json:"decision"`
		Accepted bool   `json:"accepted"`
	}
	status, f := d.call(ctx, d.EER, r.Principal, http.MethodPost, "/v1/executions/"+url.PathEscape(execution)+"/approval", r.InvocationID, body, &out)
	if f != nil {
		return nil, f
	}
	res, _ := json.Marshal(map[string]any{"system": "eer", "kind": "execution", "id": execution, "decision": out.Decision, "accepted": out.Accepted, "httpStatus": status})
	return res, nil
}

// webhook posts the invocation to the app's backend, signed: Idp-Signature: t=<unix>,v1=<hex
// HMAC-SHA256 of "<t>.<body>">. The app must not trust an unsigned or stale request.
func (d *Dispatcher) webhook(ctx context.Context, r Request) (json.RawMessage, *Failure) {
	if len(d.WebhookSecret) == 0 {
		return nil, failure("TARGET_UNAVAILABLE", 0, "no webhook signing secret is configured").ofCredential() // the workspace's own, for every app
	}
	payload := map[string]any{
		"invocationId": r.InvocationID, "workspace": map[string]string{"id": r.Workspace.ID, "name": r.Workspace.Name},
		"subject": r.Principal.Subject, "tenant": r.Principal.Tenant, "app": r.App, "appVersion": r.AppVersion, "action": r.Action.Name, "input": r.Input,
	}
	if r.Item != nil {
		payload["item"] = map[string]any{"itemId": r.Item.ID, "ref": r.Item.Ref}
	}
	if r.Context != nil {
		payload["entities"] = r.Context.Entities
	}
	body, _ := json.Marshal(payload)
	ts := strconv.FormatInt(d.now().Unix(), 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Action.Target.URL, bytes.NewReader(body))
	if err != nil {
		return nil, failure("TARGET_UNAVAILABLE", 0, "webhook: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idp-Signature", "t="+ts+",v1="+Sign(d.WebhookSecret, ts, body))
	req.Header.Set("Idempotency-Key", r.InvocationID)
	hc := d.WebhookHTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, failure("TARGET_UNAVAILABLE", 0, "webhook unreachable")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, failure("TARGET_REJECTED", resp.StatusCode, "webhook answered HTTP %d", resp.StatusCode)
	}
	res := map[string]any{"system": "app:" + r.App, "httpStatus": resp.StatusCode}
	if json.Valid(raw) && len(bytes.TrimSpace(raw)) > 0 {
		res["body"] = json.RawMessage(raw)
	}
	b, _ := json.Marshal(res)
	return b, nil
}

// Sign computes the webhook signature of body at timestamp ts.
func Sign(secret []byte, ts string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts + "."))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// Verify checks a webhook signature header against body, accepting timestamps within tolerance of
// now (for app backends written in Go; the TypeScript SDK has its own).
func Verify(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	var ts, sig string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sig == "" {
		return errors.New("malformed signature header")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return errors.New("signature timestamp outside the tolerance")
	}
	want := Sign(secret, ts, body)
	if !hmac.Equal([]byte(want), []byte(sig)) {
		return errors.New("signature mismatch")
	}
	return nil
}

// call sends one JSON request to a downstream on behalf of p (see Downstream.Do).
func (d *Dispatcher) call(ctx context.Context, ds *Downstream, p authorization.Principal, method, path, idempotencyKey string, body, out any) (int, *Failure) {
	return ds.Do(ctx, p, method, path, idempotencyKey, body, out)
}

// Do sends one JSON request (no body when body is nil) with the credential this downstream uses for
// p and decodes a 2xx answer into out. Downstream errors keep the downstream's code when it gives
// one ({"error":{"code"}} or a problem's "code").
func (ds *Downstream) Do(ctx context.Context, p authorization.Principal, method, path, idempotencyKey string, body, out any) (int, *Failure) {
	token, err := ds.bearer(p)
	if err != nil {
		return 0, ds.noCredential(err)
	}
	timeout := ds.Timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	return ds.send(ctx, token, timeout, method, path, idempotencyKey, body, out, nil)
}

// send is Do with a credential at hand and a time limit of the call's own. sent, when given, is set once the request's head was written to a
// connection: from then on the downstream may have acted on it, whatever comes back.
func (ds *Downstream) send(ctx context.Context, token string, timeout time.Duration, method, path, idempotencyKey string, body, out any, sent *atomic.Bool) (int, *Failure) {
	if sent != nil {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(cctx, method, strings.TrimRight(ds.Endpoint, "/")+path, rd)
	if err != nil {
		return 0, ds.noRequest(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	hc := ds.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, ds.unreachable(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		given := downstreamCode(answer)
		code := workspace.RelayedCode(given, resp.StatusCode)
		kind := "TARGET_REJECTED"
		if resp.StatusCode >= 500 {
			kind = "TARGET_UNAVAILABLE"
		}
		// the page and the operator go by the status and the code (D80): they stay; what is no code is its status (D93), and the log has it
		f := failure(kind, resp.StatusCode, "%s answered %d %s", ds.name(), resp.StatusCode, code).
			because(fmt.Errorf("%s answered %d %s", ds.Endpoint, resp.StatusCode, workspace.Shorten(cmp.Or(given, code), 200)))
		f.given, f.said = given, downstreamMessage(answer)
		return resp.StatusCode, f
	}
	if out != nil && len(answer) > 0 {
		if err := json.Unmarshal(answer, out); err != nil {
			return resp.StatusCode, failure("TARGET_UNAVAILABLE", resp.StatusCode, "malformed answer")
		}
	}
	return resp.StatusCode, nil
}

func downstreamCode(raw []byte) string {
	var e struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return ""
	}
	if e.Error.Code != "" {
		return e.Error.Code
	}
	return e.Code
}

// downstreamMessage is the message of {"error":{"message"}}, "" when there is none.
func downstreamMessage(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	return e.Error.Message
}

// Open sends one request for p with a streamed body and returns the live response: the caller reads and closes its body. No
// overall timeout applies (an upload or a download may take as long as the ctx allows); the credential is the one this downstream
// uses for p, never another. length is the body's size when known, -1 when not; a nil body sends none. A Failure is returned when
// the request could not be made or sent; err is what the transport said (a body that failed to read comes back here).
func (ds *Downstream) Open(ctx context.Context, p authorization.Principal, method, path string, header map[string]string, body io.Reader, length int64) (*http.Response, *Failure, error) {
	token, err := ds.bearer(p)
	if err != nil {
		return nil, ds.noCredential(err), nil
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(ds.Endpoint, "/")+path, body)
	if err != nil {
		return nil, ds.noRequest(err), nil
	}
	if body != nil {
		if length == 0 {
			req.Body = http.NoBody
		}
		if length >= 0 {
			req.ContentLength = length
		} else {
			req.ContentLength = -1
		}
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	hc := ds.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, ds.unreachable(err), err
	}
	return resp, nil, nil
}
