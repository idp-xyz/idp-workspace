package schedule

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

const (
	pendingTTL = 10 * time.Minute
	keepAlive  = 7 * 24 * time.Hour // the identity provider's idle limit of an offline session must be longer
	remindFor  = 7 * 24 * time.Hour
	maxParam   = 4096
	// DefaultGrantTTL and MaxGrantTTL bound how long a grant lasts before the member is asked again.
	DefaultGrantTTL = 90 * 24 * time.Hour
	MaxGrantTTL     = 365 * 24 * time.Hour
)

// Problem codes of the consent.
const (
	CodeStateInvalid = "SCHEDULE_GRANT_STATE_INVALID"
	CodeStateExpired = "SCHEDULE_GRANT_STATE_EXPIRED"
	CodeDenied       = "SCHEDULE_GRANT_DENIED"
	CodeFailed       = "SCHEDULE_GRANT_FAILED"
	CodeMismatch     = "SCHEDULE_GRANT_MISMATCH"
	CodeUnavailable  = "SCHEDULE_GRANT_UNAVAILABLE"
)

// Grants are the members' offline grants (D129).
type Grants struct {
	Store  *postgres.Store
	Client *Client
	Keys   *Keys
	// Verify is the check this service makes of every caller's token.
	Verify func(ctx context.Context, token string) (authorization.Principal, error)
	TTL    time.Duration // 0 = DefaultGrantTTL
	Log    *slog.Logger
	Now    func() time.Time

	mu    sync.Mutex
	read  map[string]authorization.Principal // tenant and member -> the last token, for reading only
	later map[string]time.Time               // a keep-alive that did not succeed is tried again then
}

func (g *Grants) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *Grants) log() *slog.Logger { return cmp.Or(g.Log, slog.Default()) }

func hashOf(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

func random() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Start begins a consent of the member's: what the identity provider will send back is only taken from this member, once, within ten minutes.
func (g *Grants) Start(ctx context.Context, p authorization.Principal) (*workspace.ScheduleGrantStart, error) {
	state, err := random()
	if err != nil {
		return nil, err
	}
	verifier, err := random()
	if err != nil {
		return nil, err
	}
	sealed, err := g.Keys.seal(p.Tenant, purposeVerifier, p.Subject, verifier)
	if err != nil {
		return nil, err
	}
	if err := g.Store.PutPendingGrant(ctx, p.Tenant, p.Subject, postgres.PendingGrant{StateHash: hashOf(state), Verifier: sealed, ExpiresAt: g.now().Add(pendingTTL)}); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))
	return &workspace.ScheduleGrantStart{URL: g.Client.authorizeURL(state, base64.RawURLEncoding.EncodeToString(sum[:]))}, nil
}

// Callback is what the identity provider's redirect carried, exactly as the browser received it.
type Callback struct {
	Code  string `json:"code"`
	State string `json:"state"`
	Iss   string `json:"iss"`
	Error string `json:"error"`
}

// Finish completes a consent. The state must be one this member started; it is consumed first, whatever comes of it. What the code brings must be the
// member's own: their token's sub, their tenant and their name here. Another person's is thrown away and not revoked: on a computer that is shared it may
// be of the session in which that person gave a grant of their own, and revoking it would end that one.
func (g *Grants) Finish(ctx context.Context, p authorization.Principal, c Callback) (*postgres.GrantRow, error) {
	if len(c.Code) > maxParam || len(c.State) > maxParam || len(c.Iss) > maxParam || len(c.Error) > maxParam {
		return nil, transport.Fail(422, "INVALID", "the callback's parameters are too long")
	}
	pending, err := g.Store.TakePendingGrant(ctx, p.Tenant, p.Subject, hashOf(c.State))
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return nil, transport.Fail(400, CodeStateInvalid, "this consent is not one you started, or was used already")
	}
	if !g.now().Before(pending.ExpiresAt) {
		return nil, transport.Fail(400, CodeStateExpired, "this consent expired; start again")
	}
	if c.Error != "" {
		return nil, transport.Fail(400, CodeDenied, "the consent was not given")
	}
	failed := transport.Fail(400, CodeFailed, "the consent could not be completed; start again")
	if c.Code == "" || c.Iss != "" && g.Client.Issuer != "" && c.Iss != g.Client.Issuer {
		return nil, failed
	}
	verifier, _, err := g.Keys.open(p.Tenant, purposeVerifier, p.Subject, pending.Verifier)
	if err != nil {
		return nil, failed
	}
	tok, scope, err := g.Client.exchangeCode(ctx, c.Code, verifier)
	if errors.Is(err, errRefused) {
		return nil, failed
	}
	if err != nil {
		g.log().Warn("schedules: a consent could not be completed", "cause", transport.Cause(err))
		return nil, transport.Fail(502, CodeUnavailable, "the identity provider did not answer; start again")
	}
	if tok.refresh == "" || scope != "" && !strings.Contains(" "+scope+" ", " offline_access ") {
		g.log().Warn("schedules: the identity provider gave no offline grant; the member needs the role offline_access and the client its scope")
		return nil, failed
	}
	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	who, err := g.Verify(vctx, tok.access)
	if err != nil || who.TokenSubject == "" {
		g.log().Warn("schedules: the token of a consent does not pass this service's own check; the client needs its audience and the scope basic")
		return nil, failed
	}
	if who.Tenant != p.Tenant || who.Subject != p.Subject || who.TokenSubject != p.TokenSubject {
		g.log().Warn("schedules: a consent was given by somebody else than who started it; it is not kept")
		return nil, transport.Fail(409, CodeMismatch, "the consent was given by another account than yours; sign in there as yourself and start again")
	}
	sealed, err := g.Keys.seal(p.Tenant, purposeToken, p.Subject, tok.refresh)
	if err != nil {
		return nil, err
	}
	ttl := g.TTL
	if ttl <= 0 {
		ttl = DefaultGrantTTL
	}
	return g.Store.StoreGrant(ctx, p.Tenant, p.Subject, postgres.NewGrant{TokenSubject: who.TokenSubject, SID: sidOf(tok.access), Sealed: sealed, ExpiresAt: g.now().Add(min(ttl, MaxGrantTTL))})
}

// Stop ends the use of the member's grant at their wish. The identity provider is asked at once to take it back; when it does not, Maintain asks again
// until it has.
func (g *Grants) Stop(ctx context.Context, p authorization.Principal) (*postgres.GrantRow, error) {
	g.forget(p.Tenant, p.Subject)
	row, err := g.Store.WithdrawGrant(ctx, p.Tenant, p.Subject, "stopped")
	if err != nil || row.State != workspace.GrantRevoking {
		return row, err
	}
	if err := g.RevokeNow(ctx, p.Tenant, p.Subject); err != nil {
		g.log().Warn("schedules: a grant could not be revoked; it is tried again", "cause", transport.Cause(err))
		return row, g.Store.RevokeLater(ctx, p.Tenant, p.Subject)
	}
	return g.Store.ScheduleGrant(ctx, p.Tenant, p.Subject)
}

// NoGrant says that a member's grant cannot be used: Code is what their schedules are paused with.
type NoGrant struct{ Code string }

func (e *NoGrant) Error() string { return "no grant: " + e.Code }

// errUnavailable is no word about the grant: the identity provider, the database or somebody else's refresh was in the way.
var errUnavailable = errors.New("the grant could not be refreshed")

// Token refreshes the member's grant, really and every time: a token of before may still be exchanged after the member has signed out everywhere, so it
// proves nothing. Nothing is locked while the identity provider is asked; what it answers is written under the mark of this refresh or not at all.
func (g *Grants) Token(ctx context.Context, tenant, subject string) (authorization.Principal, error) {
	none := authorization.Principal{}
	for try := 0; try < 100 && ctx.Err() == nil; try++ {
		// asked without the caller's end: a lease whose answer was not waited for would be nobody's until it ends
		lctx, done := context.WithTimeout(context.WithoutCancel(ctx), refreshHold)
		row, mark, err := g.Store.LeaseRefresh(lctx, tenant, subject, refreshHold)
		done()
		switch {
		case err != nil:
			return none, transport.Hide(errUnavailable.Error(), err)
		case row.State == workspace.GrantRefused:
			return none, &NoGrant{Code: workspace.PausedGrantRefused}
		case row.State != workspace.GrantActive:
			return none, &NoGrant{Code: workspace.PausedNoGrant}
		case mark == "": // somebody else is at it; theirs is not ours, so ours comes after
			select {
			case <-ctx.Done():
				return none, transport.Hide(errUnavailable.Error(), ctx.Err())
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}
		// from here to the write the caller's end does not count: a token the provider has given and nobody wrote down ends the grant
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshHold)
		who, again, err := g.refresh(rctx, row, mark)
		cancel()
		if !again {
			return who, err
		}
	}
	return none, transport.Hide(errUnavailable.Error(), ctx.Err())
}

// refresh does one refresh under its mark. again: the grant changed meanwhile, and what it is now has to be read.
func (g *Grants) refresh(ctx context.Context, row *postgres.GrantRow, mark string) (who authorization.Principal, again bool, err error) {
	none := authorization.Principal{}
	give := func(err error) (authorization.Principal, bool, error) {
		if eerr := g.Store.EndRefresh(ctx, row.Tenant, row.Subject, mark); eerr != nil {
			g.log().Warn("schedules: the lease of a refresh could not be given back; it ends by itself", "cause", transport.Cause(eerr))
		}
		return none, false, transport.Hide(errUnavailable.Error(), err)
	}
	refused := func() (authorization.Principal, bool, error) {
		g.forget(row.Tenant, row.Subject)
		if err := g.Store.RefuseGrant(ctx, row.Tenant, row.Subject, mark); err != nil {
			return none, false, transport.Hide(errUnavailable.Error(), err)
		}
		return none, true, nil
	}
	token, old, err := g.Keys.open(row.Tenant, purposeToken, row.Subject, row.Sealed)
	if err != nil { // the key is another, or the row was moved: nothing to tell the member, everything to tell the operator
		g.log().Error("schedules: a grant does not open with the configured key", "grant", row.GrantID)
		return give(err)
	}
	tok, err := g.Client.refresh(ctx, token)
	if errors.Is(err, errRefused) {
		g.log().Info("schedules: the identity provider refuses a grant", "grant", row.GrantID)
		return refused()
	}
	if err != nil {
		return give(err)
	}
	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	who, verr := g.Verify(vctx, tok.access)
	cancel()
	if verr == nil && (who.Tenant != row.Tenant || who.Subject != row.Subject || who.TokenSubject != row.TokenSubject) {
		g.log().Warn("schedules: a grant now gives another person's token; it is not used any more", "grant", row.GrantID)
		return refused()
	}
	var sealed []byte
	if tok.refresh != "" && tok.refresh != token || old {
		if sealed, err = g.Keys.seal(row.Tenant, purposeToken, row.Subject, cmp.Or(tok.refresh, token)); err != nil {
			return give(err)
		}
	}
	wrote, err := g.Store.StoreRefresh(ctx, row.Tenant, row.Subject, mark, sealed)
	for n := 0; err != nil && n < 3 && ctx.Err() == nil; n++ { // a new token that is not written down ends the grant: the provider takes the old one no more
		time.Sleep(200 * time.Millisecond)
		wrote, err = g.Store.StoreRefresh(ctx, row.Tenant, row.Subject, mark, sealed)
	}
	if err != nil {
		return none, false, transport.Hide(errUnavailable.Error(), err)
	}
	if !wrote {
		return none, true, nil
	}
	if verr != nil { // the keys of the provider could not be read, or its settings changed; the grant is what it was
		g.log().Warn("schedules: a refreshed token does not pass this service's own check", "grant", row.GrantID)
		return none, false, errUnavailable
	}
	who.Offline = true
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.read == nil {
		g.read = map[string]authorization.Principal{}
	}
	g.read[row.Tenant+"\x00"+row.Subject] = who
	return who, false, nil
}

func (g *Grants) forget(tenant, subject string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.read, tenant+"\x00"+subject)
}

// ReadToken is for reading a run's events only: the token of the last refresh while it lasts, else a new one.
func (g *Grants) ReadToken(ctx context.Context, tenant, subject string) (authorization.Principal, error) {
	g.mu.Lock()
	p, ok := g.read[tenant+"\x00"+subject]
	g.mu.Unlock()
	if ok && time.Until(p.Expires) > time.Minute {
		return p, nil
	}
	return g.Token(ctx, tenant, subject)
}

// Maintain does what the grants of a tenant need without anybody asking: the ones at their end are withdrawn, the members whose end is near are told, the
// ones nobody has used for a week are refreshed so that the identity provider does not take them for forgotten, and what was withdrawn is revoked.
func (g *Grants) Maintain(ctx context.Context, tenant string) error {
	expired, err := g.Store.GrantsExpired(ctx, tenant, 50)
	if err != nil {
		return err
	}
	for _, subject := range expired {
		g.forget(tenant, subject)
		if _, err := g.Store.WithdrawGrant(ctx, tenant, subject, "expired"); err != nil {
			return err
		}
	}
	if err := g.Store.RemindGrants(ctx, tenant, remindFor); err != nil {
		return err
	}
	idle, err := g.Store.GrantsToRefresh(ctx, tenant, g.now().Add(-keepAlive), 20)
	if err != nil {
		return err
	}
	for _, subject := range idle {
		if !g.mayKeep(tenant, subject) {
			continue
		}
		var none *NoGrant
		if _, err := g.Token(ctx, tenant, subject); err != nil && !errors.As(err, &none) {
			g.log().Warn("schedules: a grant could not be kept alive; it is tried again", "cause", transport.Cause(err))
		}
	}
	waiting, err := g.Store.ClaimRevocations(ctx, tenant, 10, time.Minute)
	if err != nil {
		return err
	}
	for _, row := range waiting {
		if err := g.revoke(ctx, row); err != nil {
			g.log().Warn("schedules: a grant could not be revoked; it is tried again", "cause", transport.Cause(err))
			if err := g.Store.RevokeLater(ctx, row.Tenant, row.Subject); err != nil {
				return err
			}
		}
	}
	return nil
}

// mayKeep lets one keep-alive of a member through every ten minutes.
func (g *Grants) mayKeep(tenant, subject string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for k, t := range g.later {
		if !t.After(now) {
			delete(g.later, k)
		}
	}
	k := tenant + "\x00" + subject
	if _, wait := g.later[k]; wait {
		return false
	}
	if g.later == nil {
		g.later = map[string]time.Time{}
	}
	g.later[k] = now.Add(10 * time.Minute)
	return true
}

// revoke has the identity provider take back everything of a member's that was withdrawn; each goes from the row when it has.
func (g *Grants) revoke(ctx context.Context, row *postgres.GrantRow) error {
	for _, r := range row.Revoke {
		token, _, err := g.Keys.open(row.Tenant, purposeToken, row.Subject, r.Sealed)
		if err != nil {
			g.log().Error("schedules: a withdrawn grant does not open with the configured key: it cannot be revoked")
			return err
		}
		if err := g.Client.revoke(ctx, token); err != nil {
			return err
		}
		if err := g.Store.Revoked(ctx, row.Tenant, row.Subject, r); err != nil {
			return err
		}
	}
	return nil
}

// RevokeNow revokes what a member has withdrawn, now: the erasure of a member waits for it.
func (g *Grants) RevokeNow(ctx context.Context, tenant, subject string) error {
	row, err := g.Store.ScheduleGrant(ctx, tenant, subject)
	if err != nil {
		return err
	}
	g.forget(tenant, subject)
	return g.revoke(ctx, row)
}
