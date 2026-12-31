package integration

// D129: the offline grant of a member. The identity provider is a double that refreshes, rotates and revokes as the measured one does
// (.local/sched/probe/FINDINGS.md of the platform repository); the store is real.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/identity"
	"idp-workspace/internal/authorization"
	"idp-workspace/internal/schedule"
	"idp-workspace/internal/schedule/scheduletest"
	"idp-workspace/internal/transport"
	"idp-workspace/internal/workspace"
)

const (
	grantKeyA = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	grantKeyB = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
)

// scheduleProfile names members by preferred_username, as the platform does: the token's sub is another thing.
var scheduleProfile = identity.Profile{Issuer: "idp-workspace-it", Audience: "idp-workspace", TenantClaim: "tenant_id", RolesClaim: "roles", SubjectClaim: "preferred_username"}

// clock is a clock that a test moves.
type clock struct {
	mu      sync.Mutex
	at      time.Time
	waiters map[chan time.Time]time.Time
}

func newClock(at time.Time) *clock { return &clock{at: at, waiters: map[chan time.Time]time.Time{}} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.at
		return ch
	}
	c.waiters[ch] = c.at.Add(d)
	return ch
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	for ch, at := range c.waiters {
		if !at.After(c.at) {
			ch <- c.at
			delete(c.waiters, ch)
		}
	}
}

// grants is a store with members, an identity provider and the grants between them.
type grants struct {
	*env
	idp   *scheduletest.IDP
	clock *clock
	g     *schedule.Grants
	log   *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func grantKeys(t *testing.T, current, previous string) *schedule.Keys {
	t.Helper()
	k, err := schedule.NewKeys(current, previous)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newGrants(t *testing.T) *grants {
	t.Helper()
	e := newEnv(t)
	c := newClock(time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC))
	e.store.Now = c.Now
	idp := scheduletest.NewIDP(t, scheduleProfile, []byte(devSecret))
	for _, u := range []scheduletest.User{
		{Name: "bob", Sub: "sub-of-bob", Tenant: e.tenantA, Roles: []string{authorization.RoleMember}},
		{Name: "carol", Sub: "sub-of-carol", Tenant: e.tenantA, Roles: []string{authorization.RoleMember}},
		{Name: "erin", Sub: "sub-of-erin", Tenant: e.tenantB, Roles: []string{authorization.RoleAdmin}},
	} {
		idp.Put(u)
	}
	verifier, err := identity.NewDevVerifier(scheduleProfile, []byte(devSecret))
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	return &grants{env: e, idp: idp, clock: c, log: log, g: &schedule.Grants{Store: e.store, Keys: grantKeys(t, grantKeyA, ""), Verify: verifier.Verify, Now: c.Now, Log: slog.New(slog.NewTextHandler(log, nil)),
		Client: &schedule.Client{AuthorizeURL: idp.URL + "/authorize", TokenURL: idp.URL + "/token", RevokeURL: idp.URL + "/revoke", ID: scheduletest.ClientID, Scope: "openid offline_access",
			Secret: func() (string, error) { return scheduletest.ClientSecret, nil }, RedirectURL: scheduletest.Callback, Issuer: "https://login.example/realms/idp"}}}
}

func (g *grants) member(name string) authorization.Principal {
	tenant := g.tenantA
	if name == "erin" {
		tenant = g.tenantB
	}
	return authorization.Principal{Tenant: tenant, Subject: name, TokenSubject: "sub-of-" + name, Roles: []string{authorization.RoleMember}}
}

// start begins a consent and says what its address carries.
func (g *grants) start(who string) url.Values {
	g.t.Helper()
	s, err := g.g.Start(context.Background(), g.member(who))
	if err != nil {
		g.t.Fatal(err)
	}
	u, err := url.Parse(s.URL)
	if err != nil || !strings.HasPrefix(s.URL, g.idp.URL+"/authorize?") {
		g.t.Fatalf("the address: %q %v", s.URL, err)
	}
	return u.Query()
}

// consent takes a member through a whole consent, signed in at the identity provider under a session.
func (g *grants) consent(who, sid string) {
	g.t.Helper()
	q := g.start(who)
	row, err := g.g.Finish(context.Background(), g.member(who), schedule.Callback{Code: g.idp.Consent(who, sid, q.Get("code_challenge")), State: q.Get("state")})
	if err != nil || row.State != workspace.GrantActive {
		g.t.Fatalf("the consent of %s: %+v %v", who, row, err)
	}
}

func (g *grants) state(who string) string {
	g.t.Helper()
	row, err := g.store.ScheduleGrant(context.Background(), g.member(who).Tenant, who)
	if err != nil {
		g.t.Fatal(err)
	}
	return row.State
}

func (g *grants) maintain() {
	g.t.Helper()
	for _, tenant := range []string{g.tenantA, g.tenantB} {
		if err := g.g.Maintain(context.Background(), tenant); err != nil {
			g.t.Fatal(err)
		}
	}
}

// asOwner runs one query as the owner of the schema, past the row-level security.
func (e *env) asOwner(q string, args ...any) string {
	e.t.Helper()
	conn, err := pgx.Connect(context.Background(), e.ownerURL)
	if err != nil {
		e.t.Fatal(err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(context.Background(), q, args...)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			e.t.Fatal(err)
		}
		out = append(out, strings.Trim(fmt.Sprint(v), "[]"))
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return strings.Join(out, "\n")
}

// everything is the text of every row of every table.
func (e *env) everything() string {
	e.t.Helper()
	var all strings.Builder
	for _, table := range strings.Split(e.asOwner(`SELECT relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE nspname = 'public' AND relkind IN ('r', 'p') ORDER BY 1`), "\n") {
		all.WriteString(e.asOwner(`SELECT t::text FROM "` + table + `" t`))
		all.WriteString("\n")
		// bytea is shown in hexadecimal: a token that was stored as it is would not be found
		for _, col := range strings.Split(e.asOwner(`SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = $1 AND a.attnum > 0 AND a.atttypid = 'bytea'::regtype AND NOT a.attisdropped`, table), "\n") {
			if col != "" {
				all.WriteString(e.asOwner(`SELECT encode("` + col + `", 'escape') FROM "` + table + `" WHERE "` + col + `" IS NOT NULL`))
				all.WriteString("\n")
			}
		}
	}
	return all.String()
}

func problemCode(err error) string {
	var p *transport.Problem
	if errors.As(err, &p) {
		return fmt.Sprintf("%d %s", p.Status, p.Code)
	}
	return fmt.Sprint(err)
}

func TestAMemberGivesTheirGrant(t *testing.T) {
	g := newGrants(t)
	q := g.start("bob")
	if q.Get("response_type") != "code" || q.Get("client_id") != scheduletest.ClientID || q.Get("redirect_uri") != scheduletest.Callback || q.Get("code_challenge_method") != "S256" ||
		!strings.Contains(q.Get("scope"), "offline_access") || q.Get("prompt") != "consent" || len(q.Get("state")) < 40 {
		t.Fatalf("the address asks for %v", q)
	}
	if db := g.everything(); strings.Contains(db, q.Get("state")) {
		t.Error("the state is in the database, not only its hash")
	}
	g.consent("bob", "sid-1")
	if form := g.idp.LastForm("authorization_code"); form["code_verifier"] == "" || strings.Contains(g.everything(), form["code_verifier"]) {
		t.Errorf("the verifier: %v", form)
	}
	who, err := g.g.Token(context.Background(), g.tenantA, "bob")
	if err != nil || who.Subject != "bob" || who.TokenSubject != "sub-of-bob" || who.Tenant != g.tenantA || !who.Offline || !who.Has(authorization.RoleMember) {
		t.Fatalf("the grant gives %+v, %v", who, err)
	}
	if n, _, _ := g.idp.Counts(); n != 1 {
		t.Fatalf("%d refreshes", n)
	}
	if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := g.idp.Counts(); n != 2 {
		t.Errorf("a token to start with must really be refreshed every time: %d refreshes for 2", n)
	}
	if _, err := g.g.ReadToken(context.Background(), g.tenantA, "bob"); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := g.idp.Counts(); n != 2 {
		t.Errorf("a token to read with may be the last one: %d refreshes", n)
	}
	var none *schedule.NoGrant
	if _, err := g.g.Token(context.Background(), g.tenantA, "carol"); !errors.As(err, &none) || none.Code != workspace.PausedNoGrant {
		t.Errorf("a member without a grant: %v", err)
	}
	for _, secret := range append(g.idp.RefreshTokens(), scheduletest.ClientSecret, q.Get("state")) {
		if strings.Contains(g.log.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}

// T1: a grant is only ever kept for the person who gave it.
func TestAGrantIsNotTakenFromOrForAnotherPerson(t *testing.T) {
	g := newGrants(t)
	ctx := context.Background()
	finish := func(as string, c schedule.Callback) string {
		_, err := g.g.Finish(ctx, g.member(as), c)
		return problemCode(err)
	}
	// carol is made to open the address bob started; what she consents to must not become bob's
	q := g.start("bob")
	if got := finish("bob", schedule.Callback{Code: g.idp.Consent("carol", "sid-c", q.Get("code_challenge")), State: q.Get("state")}); got != "409 "+schedule.CodeMismatch {
		t.Errorf("carol's grant put under bob's name: %s", got)
	}
	// bob's browser is led back to carol's page: what he consented to must not become hers, and her page cannot use his state
	q = g.start("bob")
	if got := finish("carol", schedule.Callback{Code: g.idp.Consent("bob", "sid-b", q.Get("code_challenge")), State: q.Get("state")}); got != "400 "+schedule.CodeStateInvalid {
		t.Errorf("another member's state: %s", got)
	}
	if got := finish("erin", schedule.Callback{Code: "x", State: q.Get("state")}); got != "400 "+schedule.CodeStateInvalid {
		t.Errorf("another tenant's state: %s", got)
	}
	// the same name in another tenant is another person
	g.idp.Put(scheduletest.User{Name: "bob", Sub: "sub-of-bob", Tenant: g.tenantB, Roles: []string{authorization.RoleMember}})
	q = g.start("bob")
	if got := finish("bob", schedule.Callback{Code: g.idp.Consent("bob", "sid-b", q.Get("code_challenge")), State: q.Get("state")}); got != "409 "+schedule.CodeMismatch {
		t.Errorf("another tenant's bob: %s", got)
	}
	// and so is one whose account has the name now
	g.idp.Put(scheduletest.User{Name: "bob", Sub: "sub-of-the-next-bob", Tenant: g.tenantA, Roles: []string{authorization.RoleMember}})
	q = g.start("bob")
	if got := finish("bob", schedule.Callback{Code: g.idp.Consent("bob", "sid-b", q.Get("code_challenge")), State: q.Get("state")}); got != "409 "+schedule.CodeMismatch {
		t.Errorf("another account of the same name: %s", got)
	}
	// a member is known here by the name; the account that is asked for must have it still
	g.idp.Put(scheduletest.User{Name: "robert", Sub: "sub-of-bob", Tenant: g.tenantA, Roles: []string{authorization.RoleMember}})
	q = g.start("bob")
	if got := finish("bob", schedule.Callback{Code: g.idp.Consent("robert", "sid-b", q.Get("code_challenge")), State: q.Get("state")}); got != "409 "+schedule.CodeMismatch {
		t.Errorf("the account under another name: %s", got)
	}
	if g.state("bob") != workspace.GrantNone || g.state("carol") != workspace.GrantNone {
		t.Error("something was kept")
	}
	if _, revoked, _ := g.idp.Counts(); revoked != 0 {
		t.Errorf("a grant that was not kept was revoked %d times: it may be of a session in which its owner gave their own", revoked)
	}
	g.idp.Put(scheduletest.User{Name: "bob", Sub: "sub-of-bob", Tenant: g.tenantA, Roles: []string{authorization.RoleMember}})

	// once, in time, and only with what belongs to it
	q = g.start("bob")
	cb := schedule.Callback{Code: g.idp.Consent("bob", "sid-1", q.Get("code_challenge")), State: q.Get("state")}
	if got := finish("bob", cb); got != "<nil>" {
		t.Fatalf("the member's own: %s", got)
	}
	cb.Code = g.idp.Consent("bob", "sid-1", q.Get("code_challenge"))
	if got := finish("bob", cb); got != "400 "+schedule.CodeStateInvalid {
		t.Errorf("used twice: %s", got)
	}
	q = g.start("bob")
	g.clock.Add(10 * time.Minute)
	if got := finish("bob", schedule.Callback{Code: g.idp.Consent("bob", "sid-1", q.Get("code_challenge")), State: q.Get("state")}); got != "400 "+schedule.CodeStateExpired {
		t.Errorf("ten minutes later: %s", got)
	}
	other := g.start("bob")
	q = g.start("bob")
	if got := finish("bob", schedule.Callback{Code: g.idp.Consent("bob", "sid-1", other.Get("code_challenge")), State: q.Get("state")}); got != "400 "+schedule.CodeFailed {
		t.Errorf("a code of another start (PKCE): %s", got)
	}
	q = g.start("bob")
	if got := finish("bob", schedule.Callback{State: q.Get("state"), Error: "access_denied"}); got != "400 "+schedule.CodeDenied {
		t.Errorf("no consent: %s", got)
	}
	q = g.start("bob")
	if got := finish("bob", schedule.Callback{Code: g.idp.Consent("bob", "sid-1", q.Get("code_challenge")), State: q.Get("state"), Iss: "https://other.example"}); got != "400 "+schedule.CodeFailed {
		t.Errorf("another issuer: %s", got)
	}
}

func TestAConsentThatBringsNoOfflineGrantIsNotTaken(t *testing.T) {
	g := newGrants(t)
	for name, knob := range map[string]func(k *scheduletest.Knobs){
		"no refresh token":  func(k *scheduletest.Knobs) { k.NoRefresh = true },
		"no offline_access": func(k *scheduletest.Knobs) { k.Scope = "openid basic" },
		"no sub":            func(k *scheduletest.Knobs) { k.NoSub = true },
		"another's key":     func(k *scheduletest.Knobs) { k.Forged = true },
	} {
		g.idp.Set(func(k *scheduletest.Knobs) { *k = scheduletest.Knobs{}; knob(k) })
		q := g.start("bob")
		_, err := g.g.Finish(context.Background(), g.member("bob"), schedule.Callback{Code: g.idp.Consent("bob", "s", q.Get("code_challenge")), State: q.Get("state")})
		if problemCode(err) != "400 "+schedule.CodeFailed {
			t.Errorf("%s: %v", name, err)
		}
	}
	q := g.start("bob")
	g.idp.Set(func(k *scheduletest.Knobs) { *k = scheduletest.Knobs{Down: true} })
	_, err := g.g.Finish(context.Background(), g.member("bob"), schedule.Callback{Code: "c", State: q.Get("state")})
	if problemCode(err) != "502 "+schedule.CodeUnavailable {
		t.Errorf("no answer: %v", err)
	}
	if g.state("bob") != workspace.GrantNone {
		t.Error("something was kept")
	}
}

// T2: the database alone gives nobody a grant, and a grant that is stopped is really taken back.
func TestADatabaseWithoutTheKeyGivesNothing(t *testing.T) {
	g := newGrants(t)
	ctx := context.Background()
	g.consent("bob", "sid-b")
	g.consent("carol", "sid-c")
	g.consent("erin", "sid-e")
	g.start("bob") // one that is not finished
	db := g.everything()
	for _, tok := range g.idp.RefreshTokens() {
		if strings.Contains(db, tok) {
			t.Errorf("the refresh token %s is in the database as it is", tok)
		}
	}
	// a row that is given another's sealed token does not open: not another member's, not another tenant's
	refreshed, _, _ := g.idp.Counts()
	g.asOwner(`UPDATE schedule_members SET sealed_token = (SELECT sealed_token FROM schedule_members WHERE subject = 'bob') WHERE subject IN ('carol', 'erin') RETURNING subject`)
	for _, who := range []string{"carol", "erin"} {
		if p, err := g.g.Token(ctx, g.member(who).Tenant, who); err == nil {
			t.Errorf("%s runs with bob's grant: %+v", who, p)
		}
		if g.state(who) != workspace.GrantActive {
			t.Errorf("%s: a grant that does not open is the operator's trouble, not a refusal", who)
		}
	}
	if n, _, _ := g.idp.Counts(); n != refreshed {
		t.Error("the identity provider was asked with another's token")
	}
	// another tenant does not even see the row
	if row, err := g.store.ScheduleGrant(ctx, g.tenantB, "bob"); err != nil || row.State != workspace.GrantNone {
		t.Errorf("tenant B reads bob's grant: %+v %v", row, err)
	}

	// the member stops it while the revocation endpoint is broken: what is sealed stays until it has been taken back
	g.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 503 })
	if row, err := g.g.Stop(ctx, g.member("bob")); err != nil || row.State != workspace.GrantRevoking {
		t.Fatalf("stopped: %+v %v", row, err)
	}
	var none *schedule.NoGrant
	if _, err := g.g.Token(ctx, g.tenantA, "bob"); !errors.As(err, &none) || none.Code != workspace.PausedNoGrant {
		t.Errorf("a stopped grant still gives a token: %v", err)
	}
	for range 3 {
		g.maintain()
		g.clock.Add(2 * time.Hour)
		if g.state("bob") != workspace.GrantRevoking || g.idp.Alive("bob") != 1 {
			t.Fatalf("after a revocation that failed: state %s, %d sessions alive", g.state("bob"), g.idp.Alive("bob"))
		}
		if g.asOwner(`SELECT jsonb_array_length(revoke) FROM schedule_members WHERE subject = 'bob'`) != "1" {
			t.Fatal("what is to be revoked is gone before it was")
		}
	}
	if _, asked, _ := g.idp.Counts(); asked != 3 {
		t.Errorf("%d revocations asked for in three rounds", asked)
	}
	g.maintain()
	g.maintain() // the pause after a failure holds
	if _, asked, _ := g.idp.Counts(); asked != 4 {
		t.Errorf("a revocation that just failed is asked again at once: %d", asked)
	}
	g.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 0 })
	g.clock.Add(2 * time.Hour)
	g.maintain()
	if g.state("bob") != workspace.GrantNone || g.idp.Alive("bob") != 0 {
		t.Errorf("in the end: state %s, %d sessions alive", g.state("bob"), g.idp.Alive("bob"))
	}
	if g.asOwner(`SELECT coalesce(sealed_token::text, '-') || jsonb_array_length(revoke) FROM schedule_members WHERE subject = 'bob'`) != "-0" {
		t.Error("something sealed is left")
	}
}

func TestTheGrantKeyIsReplaced(t *testing.T) {
	g := newGrants(t)
	ctx := context.Background()
	g.consent("bob", "sid-1")
	sealed := `SELECT sealed_token::text FROM schedule_members WHERE subject = 'bob'`
	before := g.asOwner(sealed)
	if _, err := g.g.Token(ctx, g.tenantA, "bob"); err != nil || g.asOwner(sealed) != before {
		t.Fatalf("a refresh with nothing new writes the token again: %v", err)
	}
	g.g.Keys = grantKeys(t, grantKeyB, grantKeyA)
	if _, err := g.g.Token(ctx, g.tenantA, "bob"); err != nil {
		t.Fatalf("with the key of before at hand: %v", err)
	}
	if g.asOwner(sealed) == before {
		t.Error("what the key of before had sealed is not sealed with the present one")
	}
	g.g.Keys = grantKeys(t, grantKeyB, "")
	if _, err := g.g.Token(ctx, g.tenantA, "bob"); err != nil {
		t.Errorf("without the key of before: %v", err)
	}
}

// What the identity provider says decides: only invalid_grant is a refusal.
func TestAGrantThatIsRefusedAndOneThatCannotBeAsked(t *testing.T) {
	for name, end := range map[string]func(g *grants){
		"the account is disabled": func(g *grants) {
			g.idp.Put(scheduletest.User{Name: "bob", Sub: "sub-of-bob", Tenant: g.tenantA, Disabled: true})
		},
		"the consent is withdrawn, or signed out everywhere": func(g *grants) { g.idp.Withdraw("bob") },
		"it gives another person's token":                    func(g *grants) { g.idp.Set(func(k *scheduletest.Knobs) { k.RefreshAs = "carol" }) },
	} {
		t.Run(name, func(t *testing.T) {
			g := newGrants(t)
			g.consent("bob", "sid-1")
			g.idp.Set(func(k *scheduletest.Knobs) { k.Down = true })
			var none *schedule.NoGrant
			if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err == nil || errors.As(err, &none) || g.state("bob") != workspace.GrantActive {
				t.Fatalf("no answer is no refusal: %v, %s", err, g.state("bob"))
			}
			// nor is a token this service cannot check, and it is not used
			g.idp.Set(func(k *scheduletest.Knobs) { k.Down, k.Forged = false, true })
			if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err == nil || errors.As(err, &none) || g.state("bob") != workspace.GrantActive {
				t.Fatalf("a token with another key: %v, %s", err, g.state("bob"))
			}
			g.idp.Set(func(k *scheduletest.Knobs) { k.Forged = false })
			if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err != nil {
				t.Fatalf("after the outage: %v", err)
			}
			end(g)
			if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); !errors.As(err, &none) || none.Code != workspace.PausedGrantRefused {
				t.Fatalf("refused: %v", err)
			}
			if g.state("bob") != workspace.GrantRefused || g.asOwner(`SELECT coalesce(sealed_token::text, '-') FROM schedule_members WHERE subject = 'bob'`) != "-" {
				t.Errorf("state %s; what was sealed is kept", g.state("bob"))
			}
			n, _, _ := g.idp.Counts()
			for range 3 {
				_, _ = g.g.Token(context.Background(), g.tenantA, "bob")
				_, _ = g.g.ReadToken(context.Background(), g.tenantA, "bob")
			}
			if after, _, _ := g.idp.Counts(); after != n {
				t.Error("a refused grant is asked for again")
			}
			// the provider may have it still, and take it again once the account is enabled or the role is given back (measured): it is revoked, however long
			// that takes, and a new consent is a new grant
			g.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 503 })
			g.maintain()
			if got := g.asOwner(`SELECT state || jsonb_array_length(revoke) FROM schedule_members WHERE subject = 'bob'`); got != "refused1" {
				t.Errorf("while the provider takes nothing back: %s", got)
			}
			g.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus, k.RefreshAs = 0, "" })
			g.clock.Add(time.Hour)
			g.maintain()
			if got := g.asOwner(`SELECT state || jsonb_array_length(revoke) FROM schedule_members WHERE subject = 'bob'`); got != "refused0" || g.idp.Alive("bob") != 0 {
				t.Errorf("afterwards: %s, %d sessions alive", got, g.idp.Alive("bob"))
			}
			g.idp.Put(scheduletest.User{Name: "bob", Sub: "sub-of-bob", Tenant: g.tenantA, Roles: []string{authorization.RoleMember}})
			g.consent("bob", "sid-1")
			g.maintain()
			if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err != nil {
				t.Errorf("a new consent: %v", err)
			}
		})
	}
}

// T13: the identity provider gives a new refresh token every time and takes the old one no more.
func TestTheIdentityProviderRotatesTheRefreshToken(t *testing.T) {
	g := newGrants(t)
	ctx := context.Background()
	g.idp.Set(func(k *scheduletest.Knobs) { k.Rotate = true })
	g.consent("bob", "sid-1")
	var wg sync.WaitGroup // many at once, as two replicas would: every one of them has to see the token the one before it brought
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := g.g.Token(ctx, g.tenantA, "bob")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("one of twelve at once: %v", err)
		}
	}
	// the caller goes away while the provider answers: what it gave is written down all the same
	cctx, cancel := context.WithCancel(ctx)
	g.idp.Set(func(k *scheduletest.Knobs) { k.Before = cancel })
	_, _ = g.g.Token(cctx, g.tenantA, "bob")
	g.idp.Set(func(k *scheduletest.Knobs) { k.Before = nil })
	if _, err := g.g.Token(ctx, g.tenantA, "bob"); err != nil {
		t.Fatalf("after a caller that went away: %v", err)
	}

	// a worker dies between the answer and the write: the token it was given is lost, and the old one is good no more
	if _, mark, err := g.store.LeaseRefresh(ctx, g.tenantA, "bob", 16*time.Second); err != nil || mark == "" {
		t.Fatal(mark, err)
	}
	g.idp.Withdraw("bob") // what the provider makes of an old token that is shown to it again
	g.clock.Add(17 * time.Second)
	var none *schedule.NoGrant
	if _, err := g.g.Token(ctx, g.tenantA, "bob"); !errors.As(err, &none) || g.state("bob") != workspace.GrantRefused {
		t.Fatalf("after the crash: %v, state %s", err, g.state("bob"))
	}
	n, _, _ := g.idp.Counts()
	g.clock.Add(30 * 24 * time.Hour)
	g.maintain()
	if after, _, _ := g.idp.Counts(); after != n {
		t.Error("a grant that is lost is asked for again and again")
	}
}

// A refresh that took too long writes nothing: another one has begun since.
func TestARefreshThatWasOvertakenWritesNothing(t *testing.T) {
	g := newGrants(t)
	ctx := context.Background()
	g.consent("bob", "sid-1")
	_, first, err := g.store.LeaseRefresh(ctx, g.tenantA, "bob", 16*time.Second)
	if err != nil || first == "" {
		t.Fatal(err)
	}
	if _, second, _ := g.store.LeaseRefresh(ctx, g.tenantA, "bob", 16*time.Second); second != "" {
		t.Fatal("two refreshes at once")
	}
	g.clock.Add(17 * time.Second)
	_, second, _ := g.store.LeaseRefresh(ctx, g.tenantA, "bob", 16*time.Second)
	if second == "" {
		t.Fatal("the lease of one that died never ends")
	}
	if wrote, err := g.store.StoreRefresh(ctx, g.tenantA, "bob", first, []byte("stale")); err != nil || wrote {
		t.Errorf("the first one wrote: %v %v", wrote, err)
	}
	if err := g.store.RefuseGrant(ctx, g.tenantA, "bob", first); err != nil || g.state("bob") != workspace.GrantActive {
		t.Errorf("the first one refused the grant: %v", err)
	}
	if wrote, err := g.store.StoreRefresh(ctx, g.tenantA, "bob", second, nil); err != nil || !wrote {
		t.Errorf("the second one: %v %v", wrote, err)
	}
	// one that was stopped meanwhile stays stopped
	_, third, _ := g.store.LeaseRefresh(ctx, g.tenantA, "bob", 16*time.Second)
	if _, err := g.g.Stop(ctx, g.member("bob")); err != nil {
		t.Fatal(err)
	}
	if wrote, _ := g.store.StoreRefresh(ctx, g.tenantA, "bob", third, []byte("late")); wrote || g.state("bob") != workspace.GrantNone {
		t.Errorf("a stopped grant is active again: %v %s", wrote, g.state("bob"))
	}
}

// A run ends while its credential is being renewed: whoever asked is gone, at whatever moment, and the next one does not wait for a lease that nobody has.
func TestACallerWhoLeavesKeepsNoLease(t *testing.T) {
	g := newGrants(t)
	g.consent("bob", "sid-1")
	for i := range 150 {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(time.Duration(i)*40*time.Microsecond, cancel)
		_, _ = g.g.Token(ctx, g.tenantA, "bob")
		cancel()
		if left := g.asOwner(`SELECT count(*)::int FROM schedule_members WHERE refresh_lease IS NOT NULL`); left != "0" {
			t.Fatalf("a caller who left after %d µs has left the lease taken", i*40)
		}
	}
	if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err != nil {
		t.Error(err)
	}
}

// T16, the grant's part: a member who only has a task a month keeps their grant, and it ends when it was said to.
func TestAGrantIsKeptAliveAndEndsInTime(t *testing.T) {
	g := newGrants(t)
	g.consent("bob", "sid-1")
	last, longest := g.clock.Now(), time.Duration(0)
	seen, _, _ := g.idp.Counts()
	for range 89 * 4 {
		g.clock.Add(6 * time.Hour)
		g.maintain()
		if n, _, _ := g.idp.Counts(); n != seen {
			seen, longest, last = n, max(longest, g.clock.Now().Sub(last)), g.clock.Now()
		}
	}
	if seen < 11 || longest > 7*24*time.Hour+6*time.Hour {
		t.Errorf("%d refreshes in 89 days, the longest wait %s", seen, longest)
	}
	if g.state("bob") != workspace.GrantActive {
		t.Fatalf("after 89 days: %s", g.state("bob"))
	}
	g.clock.Add(24 * time.Hour)
	g.maintain()
	if g.state("bob") != workspace.GrantNone || g.idp.Alive("bob") != 0 {
		t.Errorf("after 90 days: %s, %d sessions alive: the end is a withdrawal, and revoked", g.state("bob"), g.idp.Alive("bob"))
	}
}

// A consent that is given again: the grant of another session is revoked, the one of the same session only replaced.
func TestAConsentIsGivenAgain(t *testing.T) {
	g := newGrants(t)
	g.consent("bob", "sid-1")
	g.consent("bob", "sid-1")
	g.maintain()
	if _, revoked, _ := g.idp.Counts(); revoked != 0 || g.state("bob") != workspace.GrantActive {
		t.Fatalf("the same session: %d revocations, %s: revoking the old token ends the new one", revoked, g.state("bob"))
	}
	g.consent("bob", "sid-2")
	g.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 500 })
	g.maintain()
	if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err != nil {
		t.Fatalf("the new one while the old one waits: %v", err)
	}
	g.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 0 })
	g.clock.Add(time.Hour)
	g.maintain()
	if _, revoked, _ := g.idp.Counts(); revoked != 2 || g.state("bob") != workspace.GrantActive || g.idp.Alive("bob") != 1 {
		t.Errorf("another session: %d revocations asked, %s, %d alive", revoked, g.state("bob"), g.idp.Alive("bob"))
	}
	if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err != nil {
		t.Errorf("the new one: %v", err)
	}
	// stopped, and given again in the same session before it was revoked
	if _, err := g.g.Stop(context.Background(), g.member("bob")); err != nil {
		t.Fatal(err)
	}
	g.consent("bob", "sid-2")
	g.maintain()
	if _, err := g.g.Token(context.Background(), g.tenantA, "bob"); err != nil {
		t.Errorf("given again before the revocation: %v", err)
	}
}
