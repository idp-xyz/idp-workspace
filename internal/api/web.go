package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/runs"
	"idp-workspace/internal/workspace"
)

// shellCSP keeps the shell to its own origin; app pages are framed only from https (or loopback in
// development) and are further confined by the frame's sandbox and the bridge's origin check (D5, D9).
func (a *API) shellCSP() string {
	connect := "'self'"
	if a.OIDC != nil { // D14: the browser reads the discovery document and calls the token endpoint
		if u, err := url.Parse(a.OIDC.Issuer); err == nil && u.Host != "" {
			connect += " " + u.Scheme + "://" + u.Host
		}
	}
	return "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; connect-src " + connect + "; " +
		"frame-src https: http://localhost:* http://127.0.0.1:*; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; object-src 'none'"
}

// web serves the built shell (D9): files under WebDir, index.html for every other path (client-side
// routes). API paths never reach here.
func (a *API) web(w http.ResponseWriter, r *http.Request) {
	if a.WebDir == "" || isAPI(r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	clean := path.Clean("/" + r.URL.Path)
	file := filepath.Join(a.WebDir, filepath.FromSlash(clean))
	if st, err := os.Stat(file); err != nil || st.IsDir() || !strings.HasPrefix(file, filepath.Clean(a.WebDir)+string(filepath.Separator)) {
		file = filepath.Join(a.WebDir, "index.html")
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	if strings.HasPrefix(clean, "/assets/") && file != filepath.Join(a.WebDir, "index.html") {
		h.Set("Cache-Control", "public, max-age=31536000, immutable") // content-hashed by the build
	} else {
		if h.Get("Cache-Control") == "" { // a page may ask for more (the OAuth callback: no-store)
			h.Set("Cache-Control", "no-cache")
		}
		h.Set("Content-Security-Policy", a.shellCSP())
		h.Set("X-Frame-Options", "DENY")
	}
	http.ServeFile(w, r, file)
}

// follow puts the "running" item and follows the run in the background (D11).
func (a *API) follow(ctx context.Context, p authorization.Principal, workspaceID, title string, result json.RawMessage, wctx *workspace.WorkContext) {
	var res struct {
		ID       string `json:"id"`
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(result, &res) != nil || res.ID == "" || a.Dispatcher == nil || a.Dispatcher.Host == nil {
		return
	}
	token, err := a.Dispatcher.Host.Bearer(p)
	if err != nil {
		return
	}
	run := runs.Run{Tenant: p.Tenant, Workspace: workspaceID, Subject: p.Subject, Token: token, RunID: res.ID, Thread: res.ThreadID, Title: title}
	if wctx != nil {
		run.Entities = wctx.Entities
	}
	if err := a.Runs.Started(ctx, run); err != nil {
		a.Log.Warn("run item not put into the inbox", "run", res.ID, "error", err)
		return
	}
	go a.Runs.Follow(run)
}

// recoverRuns asks for a round over the member's run items whose follower was lost (D73). It returns at once: nothing of it is part of the request,
// whose context is not used. The credential is the one of this request, and is asked for only when the round has something to look at.
func (a *API) recoverRuns(p authorization.Principal, workspaceID string) {
	if a.Runs == nil || a.Dispatcher == nil || a.Dispatcher.Host == nil {
		return
	}
	if !p.Expires.IsZero() && !time.Now().Before(p.Expires) { // accepted within the leeway only: idp-host may refuse it, and the round would be spent
		return
	}
	host := a.Dispatcher.Host
	a.Runs.RecoverRuns(runs.Member{Tenant: p.Tenant, Workspace: workspaceID, Subject: p.Subject}, func() (string, error) { return host.Bearer(p) })
}
