package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

// Conversations with the agents (ADR-0001 D22). The shell follows a run's AG-UI events as they happen,
// decides a tool call that waits for the member's confirmation, cancels a run and reads a conversation's
// messages - through the workspace, which relays to idp-host with the member's own credential for it
// (D16) and never with its own. The workspace reaches only what the member started from this workspace:
// its invocation records name every run and every thread, and nothing else is relayed. idp-host remains
// the owner of runs, messages and decisions; the workspace keeps no copy.

// hostID is what a run, thread or tool call id may look like before it goes into a path to idp-host.
var hostID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

func (a *API) hostTarget() (*dispatch.Downstream, error) {
	if a.Dispatcher == nil || a.Dispatcher.Host == nil {
		return nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "no idp-host is configured")
	}
	return a.Dispatcher.Host, nil
}

// owned checks that the member started the run (field "id") or the conversation (field "threadId") from
// this workspace, and returns the invocation that started it; anything else is not found, as it is not the workspace's to show.
func (a *API) owned(r *http.Request, p authorization.Principal, m *postgres.Membership, field, value string) (*workspace.Invocation, error) {
	if !hostID.MatchString(value) {
		return nil, transport.Fail(http.StatusNotFound, "NOT_FOUND", "no such "+map[string]string{"id": "run", "threadId": "conversation"}[field]+" in this workspace")
	}
	// H6: what the member deleted answers 410, not 404, so that a tab holding the old id can say so
	if gone, err := a.Store.Gone(r.Context(), p.Tenant, p.Subject, field, value); err != nil {
		return nil, err
	} else if gone {
		return nil, transport.Fail(http.StatusGone, "GONE", "this "+map[string]string{"id": "run", "threadId": "conversation"}[field]+" was deleted")
	}
	v, err := a.Store.InvocationByResult(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, field, value)
	if err != nil {
		var se *postgres.Error
		if errors.As(err, &se) && se.Code == "NOT_FOUND" {
			return nil, transport.Fail(http.StatusNotFound, "NOT_FOUND", "no such "+map[string]string{"id": "run", "threadId": "conversation"}[field]+" in this workspace")
		}
		return nil, err
	}
	return v, nil
}

// relayed prepares one relayed request: the membership, the ownership of what the path names, the
// downstream.
func (a *API) relayed(r *http.Request, p authorization.Principal, field, value string) (*dispatch.Downstream, error) {
	m, err := a.member(r, p)
	if err != nil {
		return nil, err
	}
	if _, err := a.owned(r, p, m, field, value); err != nil {
		return nil, err
	}
	return a.hostTarget()
}

func (a *API) conversations(r *http.Request, p authorization.Principal) (int, any, error) {
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := a.Store.ListConversations(r.Context(), p.Tenant, m.Workspace.ID, p.Subject, limit)
	if err != nil {
		return 0, nil, err
	}
	// deletions in progress: the member's session is alive now, so a job that waits for it is given the credential; the page shows the progress
	deleting := []workspace.ConversationDeletion{}
	if a.Erase != nil {
		a.adoptDeletions(r, p)
		if jobs, err := a.Erase.Eraser.PendingDeletions(r.Context(), p.Tenant, p.Subject); err == nil {
			for _, j := range jobs {
				deleting = append(deleting, j.View())
			}
		}
	}
	return 200, map[string]any{"conversations": out, "deletions": deleting}, nil
}

func (a *API) runGet(r *http.Request, p authorization.Principal) (int, any, error) {
	run := r.PathValue("run")
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		return 0, nil, err
	}
	return relayJSON(r.Context(), ds, p, http.MethodGet, "/v1/runs/"+url.PathEscape(run), nil)
}

func (a *API) runToolCalls(r *http.Request, p authorization.Principal) (int, any, error) {
	run := r.PathValue("run")
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		return 0, nil, err
	}
	return relayJSON(r.Context(), ds, p, http.MethodGet, "/v1/runs/"+url.PathEscape(run)+"/tool-calls", nil)
}

// runDecide confirms or rejects a tool call that waits for the member (idp-host ADR-0001 D7: only the
// run's owner may, and the member is the owner because the workspace started the run with a token
// exchanged for them).
func (a *API) runDecide(r *http.Request, p authorization.Principal) (int, any, error) {
	var in struct {
		Decision string `json:"decision"`
	}
	raw, err := readBody(r)
	if err != nil {
		return 0, nil, err
	}
	if err := decodeRaw(raw, &in); err != nil {
		return 0, nil, err
	}
	if in.Decision != "confirm" && in.Decision != "reject" {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "decision must be confirm or reject")
	}
	run, call := r.PathValue("run"), r.PathValue("call")
	if !hostID.MatchString(call) {
		return 0, nil, transport.Fail(http.StatusNotFound, "NOT_FOUND", "no such tool call")
	}
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		return 0, nil, err
	}
	status, out, err := relayJSON(r.Context(), ds, p, http.MethodPost, "/v1/runs/"+url.PathEscape(run)+"/tool-calls/"+url.PathEscape(call)+"/decide", in)
	if err == nil {
		a.Log.Info("tool call decided", "run", run, "call", call, "decision", in.Decision, "subject", p.Subject)
	}
	return status, out, err
}

// A member's answer to the agent's questions (D125), in idp-host's limits; a character is at most twelve bytes of JSON.
const (
	questionsMost        = 4
	optionsMost          = 8
	answerTextCharacters = 1_000
	replyCharacters      = 4_000
	answerBytes          = 12*max(questionsMost*answerTextCharacters, replyCharacters) + 1<<10
)

// decodeAnswer reads one of the three forms of an answer and nothing else; what it returns is what is sent. Whether it fits the questions is for
// idp-host to say, which keeps them. A refusal repeats nothing of the answer.
func decodeAnswer(body io.Reader) (in workspace.QuestionAnswer, err error) {
	refused := func(why string) (workspace.QuestionAnswer, error) {
		return workspace.QuestionAnswer{}, transport.Fail(http.StatusUnprocessableEntity, "INVALID", why)
	}
	raw, err := transport.ReadBounded(body, answerBytes)
	if errors.Is(err, transport.ErrTooLarge) {
		return refused("the answer is too long")
	}
	if err != nil || !json.Valid(raw) {
		return in, transport.Fail(http.StatusBadRequest, "BAD_REQUEST", "the body is not a JSON object")
	}
	if err := decodeRaw(raw, &in); err != nil {
		return in, err
	}
	forms := 0
	for _, given := range []bool{in.Answers != nil, in.Reply != nil, in.Skip != nil} {
		if given {
			forms++
		}
	}
	switch {
	case !utf8.Valid(raw):
		return refused("the answer must be UTF-8")
	case forms != 1:
		return refused("give answers, reply or skip, and only one of them")
	case in.Skip != nil && !*in.Skip:
		return refused("skip can only be true")
	case in.Reply != nil && strings.TrimSpace(*in.Reply) == "":
		return refused("reply is empty")
	case in.Reply != nil && (utf8.RuneCountInString(*in.Reply) > replyCharacters || strings.ContainsRune(*in.Reply, 0)):
		return refused("reply is at most 4000 characters, without NUL")
	case in.Answers != nil && (len(in.Answers) < 1 || len(in.Answers) > questionsMost):
		return refused("answers has 1 to 4 entries, one for each question")
	}
	for _, x := range in.Answers {
		for i, n := range x.Selected {
			if n < 0 || n >= optionsMost || slices.Contains(x.Selected[:i], n) {
				return refused("selected has the numbers of options, from 0 to 7, each once")
			}
		}
		if utf8.RuneCountInString(x.Text) > answerTextCharacters || strings.ContainsRune(x.Text, 0) {
			return refused("text is at most 1000 characters, without NUL")
		}
	}
	return in, nil
}

// runAnswer passes on the member's answer to the questions their run waits with (D125). It decides nothing: idp-host refuses an answer to a call that
// waits for a confirmation, as it refuses a decision on a question. The log has the form and the length, never the words.
func (a *API) runAnswer(r *http.Request, p authorization.Principal) (int, any, error) {
	in, err := decodeAnswer(r.Body)
	if err != nil {
		return 0, nil, err
	}
	run, call := r.PathValue("run"), r.PathValue("call")
	if !hostID.MatchString(call) {
		return 0, nil, transport.Fail(http.StatusNotFound, "NOT_FOUND", "no such tool call")
	}
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		return 0, nil, err
	}
	status, out, err := relayJSON(r.Context(), ds, p, http.MethodPost, "/v1/runs/"+url.PathEscape(run)+"/tool-calls/"+url.PathEscape(call)+"/answer", in)
	if err == nil {
		form, characters := "skip", 0
		if in.Reply != nil {
			form, characters = "reply", utf8.RuneCountInString(*in.Reply)
		}
		for _, x := range in.Answers {
			form, characters = "answers", characters+utf8.RuneCountInString(x.Text)
		}
		a.Log.Info("question answered", "run", run, "call", call, "form", form, "characters", characters, "subject", p.Subject)
	}
	return status, out, err
}

func (a *API) runCancel(r *http.Request, p authorization.Principal) (int, any, error) {
	run := r.PathValue("run")
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		return 0, nil, err
	}
	status, out, err := relayJSON(r.Context(), ds, p, http.MethodPost, "/v1/runs/"+url.PathEscape(run)+"/cancel", nil)
	if err == nil {
		a.Log.Info("run cancel requested", "run", run, "subject", p.Subject)
	}
	return status, out, err
}

// What a member says to a run in progress (D120), in idp-host's limits: a character is at most twelve bytes of JSON (a surrogate pair, escaped).
const (
	runMessageCharacters = 16_000
	runMessageBytes      = 12*runMessageCharacters + 1<<10
	runMessageKey        = 128
)

// decodeRunMessage reads {"content": "..."} and nothing else; what it returns is what is sent. A refusal repeats nothing of the content.
func decodeRunMessage(body io.Reader) (content string, err error) {
	refused := func(why string) (string, error) {
		return "", transport.Fail(http.StatusUnprocessableEntity, "INVALID", why)
	}
	raw, err := transport.ReadBounded(body, runMessageBytes)
	if errors.Is(err, transport.ErrTooLarge) {
		return refused("content is at most 16000 characters")
	}
	if err != nil || !json.Valid(raw) {
		return "", transport.Fail(http.StatusBadRequest, "BAD_REQUEST", "the body is not a JSON object")
	}
	var in struct {
		Content string `json:"content"`
	}
	if err := decodeRaw(raw, &in); err != nil {
		return "", err
	}
	switch {
	case !utf8.Valid(raw) || strings.ContainsRune(in.Content, 0):
		return refused("content must be text: UTF-8, without NUL")
	case strings.TrimSpace(in.Content) == "":
		return refused("content is required")
	case utf8.RuneCountInString(in.Content) > runMessageCharacters:
		return refused("content is at most 16000 characters")
	}
	return in.Content, nil
}

// runMessage passes on what the member says to their run in progress (D120): the message is idp-host's to keep, to hand to the run and to refuse. The
// caller's Idempotency-Key goes along, so that another try is not a second message. The log has the length, never the words.
func (a *API) runMessage(r *http.Request, p authorization.Principal) (int, any, error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if n := utf8.RuneCountInString(key); n < 1 || n > runMessageKey {
		return 0, nil, transport.Fail(http.StatusUnprocessableEntity, "INVALID", "Idempotency-Key is required, at most 128 characters")
	}
	content, err := decodeRunMessage(r.Body)
	if err != nil {
		return 0, nil, err
	}
	run := r.PathValue("run")
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		return 0, nil, err
	}
	status, out, err := relayJSON(r.Context(), ds, p, http.MethodPost, "/v1/runs/"+url.PathEscape(run)+"/messages", map[string]string{"content": content}, key)
	if err == nil {
		a.Log.Info("message to a run relayed", "run", run, "characters", utf8.RuneCountInString(content), "subject", p.Subject)
	}
	return status, out, err
}

func (a *API) threadMessages(r *http.Request, p authorization.Principal) (int, any, error) {
	thread := r.PathValue("thread")
	ds, err := a.relayed(r, p, "threadId", thread)
	if err != nil {
		return 0, nil, err
	}
	return relayJSON(r.Context(), ds, p, http.MethodGet, "/v1/threads/"+url.PathEscape(thread)+"/messages", nil)
}

func (a *API) threadRuns(r *http.Request, p authorization.Principal) (int, any, error) {
	thread := r.PathValue("thread")
	ds, err := a.relayed(r, p, "threadId", thread)
	if err != nil {
		return 0, nil, err
	}
	status, out, err := relayJSON(r.Context(), ds, p, http.MethodGet, "/v1/threads/"+url.PathEscape(thread)+"/runs", nil)
	if err != nil {
		return status, out, err
	}
	m, err := a.member(r, p)
	if err != nil {
		return 0, nil, err
	}
	return status, a.withRunFiles(r, p, m.Workspace.ID, out), nil
}

// withRunFiles adds to each run idp-host lists what this Workspace sent with it (D41): attachments [{position, name, mediaType, withheld?}], in the order
// sent, and unopenable [position], the ones the assistant could not open. Only runs that were sent files get the two fields; the rest of the
// answer passes through as it is. The rows are read for the caller's own subject, so a run that is not theirs gets nothing. A failure to read
// them leaves the answer without the fields (the conversation still opens); the log names the run count, never a file name.
func (a *API) withRunFiles(r *http.Request, p authorization.Principal, workspaceID string, answer json.RawMessage) json.RawMessage {
	var doc map[string]json.RawMessage
	var runs []map[string]json.RawMessage
	if json.Unmarshal(answer, &doc) != nil || json.Unmarshal(doc["runs"], &runs) != nil || len(runs) == 0 {
		return answer
	}
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		var id string
		if json.Unmarshal(run["runId"], &id) == nil && id != "" {
			ids = append(ids, id)
		}
	}
	files, err := a.Store.RunFilesOf(r.Context(), p.Tenant, workspaceID, p.Subject, ids)
	if err != nil {
		a.Log.Warn("the runs' files were not read", "runs", len(ids), "error", err)
		return answer
	}
	for _, run := range runs {
		var id string
		_ = json.Unmarshal(run["runId"], &id)
		list := files[id]
		if len(list) == 0 {
			continue
		}
		atts, open := make([]workspace.RunFileView, 0, len(list)), []int{}
		for _, f := range list {
			atts = append(atts, workspace.RunFileView{Position: f.Position, Name: f.Name, MediaType: f.MediaType, Withheld: f.Withheld})
			if f.Unopenable {
				open = append(open, f.Position)
			}
			open = append(open, f.Extra...)
		}
		slices.Sort(open)
		run["attachments"], _ = json.Marshal(atts)
		run["unopenable"], _ = json.Marshal(open)
	}
	doc["runs"], _ = json.Marshal(runs)
	out, err := json.Marshal(doc)
	if err != nil {
		return answer
	}
	return out
}

// runEvents relays the run's event log: as Server-Sent Events while the client accepts them (live, from
// `after` or Last-Event-ID, until idp-host closes the stream at the run's end or its interruption), as JSON
// otherwise.
func (a *API) runEvents(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r)
	if !p.Has(authorization.RoleMember) && !p.Has(authorization.RoleAdmin) {
		transport.WriteProblem(w, transport.Fail(http.StatusForbidden, "FORBIDDEN", "role ws-member required"))
		return
	}
	run := r.PathValue("run")
	ds, err := a.relayed(r, p, "id", run)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	path := "/v1/runs/" + url.PathEscape(run) + "/events"
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		q := url.Values{}
		for _, k := range []string{"after", "limit"} {
			if v := r.URL.Query().Get(k); v != "" {
				q.Set(k, v)
			}
		}
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		status, out, err := relayJSON(r.Context(), ds, p, http.MethodGet, path, nil)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		transport.WriteJSON(w, status, out)
		return
	}
	a.relayStream(w, r, ds, p, run, path)
}

// relayJSON sends one request to idp-host for the member and returns idp-host's answer as the
// workspace's own: the status and the JSON body pass through; a refusal keeps idp-host's code and message
// (they describe the run: NOT_FOUND, CONFLICT, INVALID) but not its address. 401 from idp-host is not the
// member's session: it is the workspace's credential that was refused. key, when there is one, is the
// caller's Idempotency-Key: no other header of a request is passed on.
func relayJSON(ctx context.Context, ds *dispatch.Downstream, p authorization.Principal, method, path string, body any, key ...string) (int, json.RawMessage, error) {
	return relayWithin(ctx, ds, p, method, path, body, relayTimeout(ds), hostProblem, key...)
}

func relayTimeout(ds *dispatch.Downstream) time.Duration {
	if ds.Timeout == 0 {
		return 10 * time.Second
	}
	return ds.Timeout
}

// relayWithin is relayJSON with a time of its own and its own reading of a refusal.
func relayWithin(ctx context.Context, ds *dispatch.Downstream, p authorization.Principal, method, path string, body any, timeout time.Duration, problem func(int, []byte) error, key ...string) (int, json.RawMessage, error) {
	token, err := ds.Bearer(p)
	if err != nil {
		return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "no credential for idp-host: "+err.Error()).Because(err)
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
		return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "the workspace could not reach idp-host").Because(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for _, k := range key {
		req.Header.Set("Idempotency-Key", k)
	}
	hc := ds.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-host is unreachable").Because(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return 0, nil, problem(resp.StatusCode, answer)
	}
	if len(bytes.TrimSpace(answer)) == 0 {
		answer = []byte("null")
	}
	if !json.Valid(answer) {
		return 0, nil, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-host answered something that is not JSON")
	}
	return resp.StatusCode, json.RawMessage(answer), nil
}

// hostProblem is the workspace's problem for idp-host's refusal.
func hostProblem(status int, answer []byte) error { return systemProblem("idp-host", status, answer) }

// systemProblem is the workspace's problem for the refusal of a system it calls for the member (idp-host, idp-cmi): the status and
// the system's own code and message pass through for a 4xx (they describe the member's object), a 5xx is only "failed", and neither
// carries an address or a token (workspace.Relayed, D94).
func systemProblem(system string, status int, answer []byte) error {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(answer, &e)
	code, msg := e.Error.Code, e.Error.Message
	if code == "" {
		code, msg = e.Code, e.Message
	}
	switch {
	case status >= 500:
		return transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", system+" failed ("+strconv.Itoa(status)+")")
	case status == http.StatusUnauthorized:
		return transport.Fail(http.StatusForbidden, "FORBIDDEN", system+" did not accept the workspace's credential for you")
	}
	if msg = workspace.Relayed(msg, 500); msg == "" {
		msg = system + " refused the request"
	}
	return transport.Fail(status, workspace.RelayedCode(code, status), msg)
}

// RelayWriteTimeout is how long one write of a relayed stream may wait for the client; tests shorten it.
var RelayWriteTimeout = 60 * time.Second

// relayStream copies idp-host's event stream to the client byte by byte and flushes what each read brought, so that text arrives as idp-host
// writes it (D77); `after` and Last-Event-ID resume from an event id. The stream ends, as one that is over, when the token it was opened with
// expires, when idp-host ends it or when it breaks off (the client reads on from its last event); the client's departure and a client that takes
// nothing for RelayWriteTimeout end it too. Each of them ends the upstream request.
func (a *API) relayStream(w http.ResponseWriter, r *http.Request, ds *dispatch.Downstream, p authorization.Principal, run, path string) {
	unreachable := func(cause error) {
		a.Log.Warn("a run's events cannot be relayed", "run", run, "error", transport.Cause(cause))
		transport.WriteProblem(w, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "the workspace could not reach idp-host"))
	}
	token, err := ds.Bearer(p)
	if err != nil {
		unreachable(err)
		return
	}
	u := strings.TrimRight(ds.Endpoint, "/") + path
	if after := r.URL.Query().Get("after"); after != "" {
		u += "?after=" + url.QueryEscape(after)
	}
	ctx := r.Context()
	if !p.Expires.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, p.Expires)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		unreachable(err)
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		req.Header.Set("Last-Event-ID", id)
	}
	hc := ds.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) { // accepted within the verifier's leeway, or expired just now: not idp-host's failure
			transport.WriteProblem(w, transport.Fail(http.StatusUnauthorized, "UNAUTHENTICATED", "the token has expired"))
			return
		}
		transport.WriteProblem(w, transport.Fail(http.StatusBadGateway, "TARGET_UNAVAILABLE", "idp-host is unreachable"))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		transport.WriteProblem(w, hostProblem(resp.StatusCode, answer))
		return
	}
	// through the ResponseController: the tracing middleware's writer is no http.Flusher, it only unwraps
	rc := http.NewResponseController(w)
	// a stream outlives the server's write timeout, one write does not outlive this one; the last extension is for the end of the response
	extend := func() { _ = rc.SetWriteDeadline(time.Now().Add(RelayWriteTimeout)) }
	defer extend()
	extend()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			extend()
			if _, werr := w.Write(buf[:n]); werr != nil || rc.Flush() != nil {
				return
			}
		}
		if err != nil {
			if err != io.EOF && ctx.Err() == nil {
				a.Log.Warn("a run's event stream broke off", "run", run, "error", breakKind(err))
			}
			return
		}
	}
}

// breakKind names how a stream broke off, without the error's own text (it may hold an address).
func breakKind(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected end"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection reset"
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	}
	return fmt.Sprintf("%T", err)
}
