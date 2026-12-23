// Package erase runs the durable jobs of H6 (ADR-0001 D37): the deletion of a member's conversation and the erasure of a subject.
//
// A conversation deletion is a row (thread_deletions) that a background worker takes through three steps, in order, retrying each:
//
//  1. a Workspace-side tombstone for every run of the thread (PutItem checks it in its own transaction, so the run follower cannot create
//     the item again);
//  2. this workspace's own data of the conversation (Eraser.Clean). It needs nothing from idp-host, so it comes before the call that needs
//     the member's session: while a job waits for that session, nothing of the conversation is visible here;
//  3. DELETE /v1/threads/{id} at idp-host with the member's own credential (204 or 404 or 410: it is gone there; idp-host redacts what it
//     passed on to idp-cmi itself).
//
// The credential of step 2 is the one the workspace uses toward idp-host for the member (the token exchanged for idp-host's audience, or
// the member's own token when the workspace forwards it): taken when the member asks, sealed under a key derived from the erasure master
// key when there is one, kept only until step 3 is done. When it is refused (the member's session has ended) or missing, the job waits in
// the state awaiting_session and the member's next authenticated request (the conversation list, the job's status) hands it a fresh one.
// A job never uses a credential that is not the member's.
package erase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/dispatch"
	"idp-workspace/internal/transport"
)

// Worker is the background worker of both jobs.
type Worker struct {
	Eraser *postgres.Eraser
	// Host is idp-host as the member's own credentials reach it: only its Endpoint, HTTP client and Timeout are used.
	Host *dispatch.Downstream
	Log  *slog.Logger
	// Interval is how often the worker looks for work when nothing kicks it (default 5s). Backoff is the delay after the n-th failed attempt
	// (default 2s doubling to 5 minutes).
	Interval time.Duration
	Backoff  func(attempts int) time.Duration

	kick chan struct{}
	mu   sync.Mutex
	mem  map[string][]byte // job id -> the member's credential, held in memory when no key can seal it
}

func (w *Worker) init() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.kick == nil {
		w.kick = make(chan struct{}, 1)
		w.mem = map[string][]byte{}
	}
}

// Kick wakes the worker now.
func (w *Worker) Kick() {
	w.init()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

func (w *Worker) logger() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

func (w *Worker) backoff(n int) time.Duration {
	if w.Backoff != nil {
		return w.Backoff(n)
	}
	d := 2 * time.Second
	for i := 0; i < n && d < 5*time.Minute; i++ {
		d *= 2
	}
	return min(d, 5*time.Minute)
}

// Hold keeps the credential in memory for the job (used when it cannot be sealed, and as the first choice of this process).
func (w *Worker) Hold(jobID, token string) {
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	if token == "" {
		delete(w.mem, jobID)
		return
	}
	w.mem[jobID] = []byte(token)
}

func (w *Worker) token(d *postgres.Deletion) (string, error) {
	if w.static() {
		return w.Host.Bearer(authorization.Principal{})
	}
	w.init()
	w.mu.Lock()
	t, ok := w.mem[d.ID]
	w.mu.Unlock()
	if ok {
		return string(t), nil
	}
	return w.Eraser.OpenToken(d), nil
}

// static reports whether idp-host is called with the workspace's own static credential, which no job holds.
func (w *Worker) static() bool { return w.Host != nil && w.Host.Auth == dispatch.AuthStatic }

// Adopt hands the member's pending jobs a fresh credential (the member has just made a request with a live session). fresh is called only
// when a job of the member is waiting for one, so a request that finds nothing waiting costs one query and no token exchange.
func (w *Worker) Adopt(ctx context.Context, tenant, subject string, fresh func() (string, error)) {
	if w.static() {
		return
	}
	pending, err := w.Eraser.PendingDeletions(ctx, tenant, subject)
	if err != nil || len(pending) == 0 {
		return
	}
	var waiting []*postgres.Deletion
	for _, d := range pending {
		if d.Step < 3 && (d.State == "awaiting_session" || (len(d.Sealed) == 0 && w.heldFor(d.ID) == "")) {
			waiting = append(waiting, d)
		}
	}
	if len(waiting) == 0 {
		return
	}
	token, err := fresh()
	if err != nil || token == "" {
		return
	}
	for _, d := range waiting {
		w.Hold(d.ID, token)
	}
	if _, err := w.Eraser.AdoptToken(ctx, tenant, subject, token); err != nil {
		w.logger().Warn("a deletion job was not given a fresh credential", "error", transport.Cause(err))
		return
	}
	w.Kick()
}

func (w *Worker) heldFor(id string) string {
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.mem[id])
}

// Held is how many member credentials this worker holds in memory.
func (w *Worker) Held() int {
	w.init()
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.mem)
}

// Run works until ctx ends.
func (w *Worker) Run(ctx context.Context) {
	w.init()
	every := w.Interval
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		w.Once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-w.kick:
		}
	}
}

// Once makes one pass over every tenant: the deletion jobs that are due, the erasures that are due.
func (w *Worker) Once(ctx context.Context) {
	tenants, err := w.Eraser.Tenants(ctx)
	if err != nil {
		w.logger().Warn("erasure worker: tenants not listed", "error", err)
		return
	}
	for _, t := range tenants {
		if ctx.Err() != nil {
			return
		}
		// objects of deleted files that an earlier try could not delete: best effort, logged, and no job or erasure waits for it
		if err := w.Eraser.SweepObjects(ctx, t); err != nil {
			w.logger().Warn("erasure worker: some objects are not deleted", "error", postgresSafe(err))
		}
		jobs, err := w.Eraser.ClaimDeletions(ctx, t, 10, 2*time.Minute)
		if err != nil {
			w.logger().Warn("erasure worker: jobs not claimed", "error", err)
		}
		for _, d := range jobs {
			w.deletion(ctx, d)
		}
		if w.Eraser.Keys == nil {
			continue
		}
		ids, err := w.Eraser.ClaimErasures(ctx, t, 10*time.Minute)
		if err != nil {
			w.logger().Warn("erasure worker: erasures not claimed", "error", err)
		}
		for _, id := range ids {
			if err := w.Eraser.PurgeErasure(ctx, t, id); err != nil {
				w.logger().Warn("erasure not complete", "erasure", id, "error", postgresSafe(err))
			}
		}
	}
	w.prune(ctx, tenants)
}

// prune forgets the credentials held for jobs that are not pending any more, wherever they finished.
func (w *Worker) prune(ctx context.Context, tenants []string) {
	if w.Held() == 0 {
		return
	}
	live := map[string]bool{}
	for _, t := range tenants {
		ids, err := w.Eraser.PendingDeletionIDs(ctx, t)
		if err != nil {
			return // not sure what is pending: keep everything
		}
		for _, id := range ids {
			live[id] = true
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for id := range w.mem {
		if !live[id] {
			delete(w.mem, id)
		}
	}
}

// postgresSafe is an error of the store as the log gets it: short, and of an object that could not be deleted the store's address without the object's
// key, which is the tenant's id and the file's (D104).
func postgresSafe(err error) string {
	s := transport.Cause(err)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// deletion takes one job through the steps it has not done.
func (w *Worker) deletion(ctx context.Context, d *postgres.Deletion) {
	fail := func(state, reason string) {
		if err := w.Eraser.Retry(ctx, d, state, reason, w.backoff(d.Attempts)); err != nil {
			w.logger().Warn("deletion job not rescheduled", "error", err)
		}
	}
	if d.Step < 1 {
		if err := w.Eraser.TombstoneRuns(ctx, d); err != nil {
			fail("retrying", "tombstone: "+safe(err))
			return
		}
		d.Step = 1
	}
	if d.Step < 2 {
		if err := w.Eraser.Clean(ctx, d); err != nil {
			fail("retrying", "cleanup: "+safe(err))
			return
		}
		d.Step = 2
	}
	token, err := w.token(d)
	if err != nil {
		fail("retrying", "credential: "+safe(err))
		return
	}
	if token == "" {
		fail("awaiting_session", "no credential for idp-host")
		return
	}
	switch err := w.hostDelete(ctx, d.Thread, token); {
	case err == nil:
	case errors.Is(err, errSession):
		w.Hold(d.ID, "")
		fail("awaiting_session", "idp-host refused the member's credential")
		return
	default:
		fail("retrying", "idp-host: "+safe(err))
		return
	}
	if err := w.Eraser.HostDeleted(ctx, d); err != nil {
		fail("retrying", "record: "+safe(err))
		return
	}
	w.Hold(d.ID, "")
	w.logger().Info("conversation deleted", "job", d.ID)
}

func safe(err error) string {
	s := err.Error()
	if len(s) > 150 {
		s = s[:150]
	}
	return s
}

var errSession = errors.New("the member's credential was refused")

// hostDelete is DELETE /v1/threads/{id} with the member's credential. 204 is the deletion; 404 and 410 mean the thread is not there to
// delete (the same call whose 204 was lost, or a thread that never reached idp-host): the member's ownership was proved here before the
// job was made, so "not there" is "gone". 401 and 403 are the session; anything else is tried again.
func (w *Worker) hostDelete(ctx context.Context, thread, token string) error {
	if w.Host == nil || w.Host.Endpoint == "" {
		return errors.New("no idp-host is configured")
	}
	timeout := w.Host.Timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodDelete, strings.TrimRight(w.Host.Endpoint, "/")+"/v1/threads/"+url.PathEscape(thread), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	hc := w.Host.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return errors.New("idp-host unreachable")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return errSession
	}
	return fmt.Errorf("idp-host answered HTTP %d", resp.StatusCode)
}
