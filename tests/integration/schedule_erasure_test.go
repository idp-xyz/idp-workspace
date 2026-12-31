package integration

// D129, D131 with H6: the erasure of a member who has schedules. From the approval nothing of theirs is started and their grant is used no more; the erasure
// ends when the identity provider has taken the grant back; another member's schedule that speaks of them stays as it is.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/schedule/scheduletest"
	"idp-workspace/internal/workspace"
)

func (s *schedules) eraser() *postgres.Eraser {
	s.t.Helper()
	ctx := context.Background()
	if err := postgres.EnsureEraserLogin(ctx, s.ownerURL, "idp_ws_it_eraser", "it-eraser-password"); err != nil {
		s.t.Fatal(err)
	}
	u, _ := url.Parse(s.ownerURL)
	u.User = url.UserPassword("idp_ws_it_eraser", "it-eraser-password")
	keys, err := postgres.NewKeys([]byte(h6Master))
	if err != nil {
		s.t.Fatal(err)
	}
	s.store.Keys = keys
	er, err := postgres.OpenEraser(ctx, u.String(), keys)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(er.Close)
	er.Now = s.clock.Now
	er.ErasureBackoff = func(int) time.Duration { return 0 }
	er.RevokeGrant = s.g.RevokeNow
	return er
}

func approve(t *testing.T, er *postgres.Eraser, tenant, subject string) string {
	t.Helper()
	ctx := context.Background()
	e, _, err := er.RequestErasure(ctx, tenant, subject, "left", "era1", "key-of-"+subject+"-0001")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := er.ApproveErasure(ctx, tenant, e.ID, "era2"); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// purge does one try of an erasure and gives its state and what its domain of the schedules says.
func purgeOnce(t *testing.T, er *postgres.Eraser, tenant, id string) (string, workspace.ErasureDomain) {
	t.Helper()
	ctx := context.Background()
	ids, err := er.ClaimErasures(ctx, tenant, time.Minute)
	if err != nil || len(ids) != 1 {
		t.Fatalf("claimed %v %v", ids, err)
	}
	_ = er.PurgeErasure(ctx, tenant, id)
	e, err := er.GetErasure(ctx, tenant, id)
	if err != nil {
		t.Fatal(err)
	}
	return e.Status, e.Domains["schedules"]
}

func TestTheErasureOfAMemberWithSchedules(t *testing.T) {
	s := newSchedules(t)
	er := s.eraser()
	ctx := context.Background()
	const phrase = "SECRET-PHRASE-OF-BOB"
	s.consent("bob", "s1")
	s.consent("carol", "s2")
	limits := postgres.DefaultScheduleLimits
	input, _ := json.Marshal(map[string]string{"message": phrase})
	mine := func(name string) string {
		sc, _, err := s.store.CreateSchedule(ctx, s.tenantA, postgres.NewSchedule{WorkspaceID: s.ws, Subject: "bob", App: "orders", Action: "order.review", Name: phrase + name, Input: input, Rule: daily("12:00"), Request: strings.Repeat("0", 64)}, limits)
		if err != nil {
			t.Fatal(err)
		}
		return sc.ID
	}
	ids := []string{mine("1"), mine("2"), mine("3")}
	if _, err := s.store.HoldSchedules(ctx, s.tenantA, "bob", false, "alice"); err != nil {
		t.Fatal(err)
	}
	// T19: carol's schedule is called bob, and says bob
	sc, _, err := s.store.CreateSchedule(ctx, s.tenantA, postgres.NewSchedule{WorkspaceID: s.ws, Subject: "carol", App: "orders", Action: "order.review", Name: "bob", Input: json.RawMessage(`{"message":"bob"}`), Rule: daily("12:00"), Request: strings.Repeat("0", 64)}, limits)
	if err != nil {
		t.Fatal(err)
	}
	s.start("bob") // a consent he began and never finished

	// one of his runs goes on, one is at idp-host and not written down yet, one waits
	s.w.Limits.ActivePerMember = 1
	s.clock.Add(time.Hour)
	s.w.Once(s.ctx)
	s.until("one of bob's and carol's", func() bool { return len(s.agents.Runs()) == 2 })
	s.until("both are written down", func() bool {
		return s.asOwner(`SELECT count(*)::int FROM schedule_firings WHERE status = 'running'`) == "2"
	})
	s.until("the others are put off", func() bool {
		return s.asOwner(`SELECT count(*)::int FROM schedule_firings WHERE status = 'due' AND lease_token IS NULL`) == "2"
	})
	a, reached, wake := s.stalled(false)
	a.After = s.clock.After
	a.Limits.ActivePerMember = 2
	s.clock.Add(20 * time.Second)
	a.Once(s.ctx)
	<-reached

	id := approve(t, er, s.tenantA, "bob")
	if s.state("bob") != workspace.GrantRevoking {
		t.Errorf("after the approval his grant is %s", s.state("bob"))
	}
	if got := s.asOwner(`SELECT string_agg(status || '/' || code, ' ' ORDER BY status, code) FROM schedule_firings WHERE subject = 'bob'`); got != "failed/erased failed/erased skipped/erased" {
		t.Errorf("his firings: %s", got)
	}
	if got := s.asOwner(`SELECT count(*)::int FROM run_tombstones WHERE run IN (SELECT run_id FROM schedule_firings WHERE subject = 'bob')`); got != "3" {
		t.Errorf("%s tombstones", got)
	}
	wake()
	s.pass(40*time.Second, 5*time.Second, s.w, a)
	s.until("his runs are cancelled", func() bool {
		n := 0
		for _, r := range s.agents.Runs() {
			if r.Owner == "bob" && r.Status == "CANCELED" {
				n++
			}
		}
		return n == 2
	})
	s.clock.Add(24 * time.Hour)
	s.w.Once(s.ctx)
	s.becomesFirst("carol", sc.ID, "skipped/still_running")
	for _, r := range s.agents.Runs() {
		if r.Owner == "bob" && r.Status != "CANCELED" {
			t.Errorf("a run of his after the approval: %+v", r)
		}
	}
	if _, err := s.g.Start(ctx, s.member("bob")); err != nil { // the route refuses it (SUBJECT_ERASED); the state alone would not
		t.Fatal(err)
	}
	s.refused(409, "SUBJECT_ERASED", "POST", "/v1/schedules/grant", "bob", nil)
	s.refused(409, "SUBJECT_ERASED", "POST", schedulesPath, "bob", wanted("new"))

	// the identity provider does not take the grant back: the erasure is not done, and says why without an address
	s.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 503 })
	status, dom := purgeOnce(t, er, s.tenantA, id)
	if status == "verified" || dom.Status != "failed" || dom.Error == "" || strings.Contains(dom.Error, "127.0.0.1") {
		t.Errorf("while it does not: %s %+v", status, dom)
	}
	if s.idp.Alive("bob") == 0 || s.asOwner(`SELECT jsonb_array_length(revoke) FROM schedule_members WHERE subject = 'bob'`) != "1" {
		t.Error("what is to be revoked is gone before it was")
	}
	s.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 0 })
	if status, dom = purgeOnce(t, er, s.tenantA, id); status != "verified" || dom.Status != "done" || dom.Rows == 0 {
		t.Fatalf("in the end: %s %+v", status, dom)
	}
	if n := s.idp.Alive("bob"); n != 0 {
		t.Errorf("%d of his sessions are alive", n)
	}
	for _, table := range []string{"schedule_members", "schedule_grant_pending", "schedules", "schedule_firings"} {
		if n := s.asOwner(`SELECT count(*)::int FROM ` + table + ` WHERE subject = 'bob'`); n != "0" {
			t.Errorf("%s rows of his in %s", n, table)
		}
	}
	all := s.everything()
	if strings.Contains(all, phrase) {
		t.Error("his words are somewhere")
	}
	for _, id := range ids {
		if strings.Contains(strings.ReplaceAll(all, "schedule:"+id, ""), "schedules,"+id) {
			t.Errorf("schedule %s is somewhere", id)
		}
	}
	// hers is as it was
	if got := s.get("carol", sc.ID); got.Name != "bob" || string(got.Input) != `{"message":"bob"}` || got.Status != workspace.ScheduleActive {
		t.Errorf("carol's schedule: %+v", got)
	}
}

// Without the settings of the grants nothing can take one back: the erasure says so and does not end. One who never gave a grant is erased all the same.
func TestAnErasureThatCannotRevoke(t *testing.T) {
	s := newSchedules(t)
	er := s.eraser()
	er.RevokeGrant = nil
	s.consent("bob", "s1")
	s.make("bob", "n", "12:00")
	s.make("dan", "n", "12:00")
	if status, _ := purgeOnce(t, er, s.tenantA, approve(t, er, s.tenantA, "dan")); status != "verified" {
		t.Errorf("one without a grant: %s", status)
	}
	id := approve(t, er, s.tenantA, "bob")
	status, dom := purgeOnce(t, er, s.tenantA, id)
	if status == "verified" || dom.Status != "failed" || !strings.Contains(dom.Error, "cannot be taken back") {
		t.Errorf("%s %+v", status, dom)
	}
	er.RevokeGrant = func(context.Context, string, string) error { return nil } // it is not believed: what is left is looked at
	if status, dom := purgeOnce(t, er, s.tenantA, id); status == "verified" || !strings.Contains(dom.Error, "not taken back yet") {
		t.Errorf("a revocation that took nothing back: %s %+v", status, dom)
	}
	er.RevokeGrant = s.g.RevokeNow
	if status, dom := purgeOnce(t, er, s.tenantA, id); status != "verified" {
		t.Errorf("with them: %s %+v", status, dom)
	}
}

// A grant that the identity provider refused, because the account was disabled, is there again when it is enabled: the erasure waits until it was revoked.
func TestTheErasureOfAMemberWhoseGrantWasRefused(t *testing.T) {
	s := newSchedules(t)
	er := s.eraser()
	s.consent("bob", "s1")
	s.idp.Put(scheduletest.User{Name: "bob", Sub: "sub-of-bob", Tenant: s.tenantA, Disabled: true})
	if _, err := s.g.Token(context.Background(), s.tenantA, "bob"); err == nil || s.state("bob") != workspace.GrantRefused {
		t.Fatalf("a disabled account: %v, %s", err, s.state("bob"))
	}
	s.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 503 })
	id := approve(t, er, s.tenantA, "bob")
	if status, dom := purgeOnce(t, er, s.tenantA, id); status == "verified" || dom.Status != "failed" {
		t.Errorf("while the provider takes nothing back: %s %+v", status, dom)
	}
	s.idp.Set(func(k *scheduletest.Knobs) { k.RevokeStatus = 0 })
	if status, dom := purgeOnce(t, er, s.tenantA, id); status != "verified" || s.idp.Alive("bob") != 0 {
		t.Errorf("in the end: %s %+v, %d sessions alive", status, dom, s.idp.Alive("bob"))
	}
}

// The roles stay apart (H6): the eraser reads and deletes what a subject has, and makes nothing; no role sees another tenant's rows.
func TestTheRolesOfTheScheduleTables(t *testing.T) {
	s := newSchedules(t)
	er := s.eraser()
	s.consent("bob", "s1")
	s.make("bob", "n", "12:00")
	ctx := context.Background()
	for _, table := range []string{"schedule_members", "schedule_grant_pending", "schedules", "schedule_firings"} {
		for _, role := range []string{"idp_ws_app", "idp_ws_eraser"} {
			n, err := s.count(ctx, er, role, s.tenantB, table)
			if err != nil || n != 0 {
				t.Errorf("%s reads %d rows of another tenant in %s: %v", role, n, table, err)
			}
		}
	}
	if got := s.asOwner(`SELECT string_agg(relname || ':' || relrowsecurity || relforcerowsecurity, ' ' ORDER BY relname) FROM pg_class WHERE relname IN ('schedule_members', 'schedule_grant_pending', 'schedules', 'schedule_firings')`); strings.Count(got, "truetrue") != 4 {
		t.Errorf("row-level security: %s", got)
	}
	rights := s.asOwner(`SELECT string_agg(table_name || ' ' || privilege_type, ', ' ORDER BY table_name, privilege_type) FROM information_schema.table_privileges WHERE grantee = 'idp_ws_eraser' AND table_name LIKE 'schedule%'`)
	if strings.Contains(rights, "INSERT") || strings.Contains(rights, "UPDATE") || strings.Contains(rights, "TRUNCATE") {
		t.Errorf("the eraser's rights: %s", rights)
	}
	if rights := s.asOwner(`SELECT string_agg(table_name || '.' || column_name, ' ' ORDER BY 1) FROM information_schema.column_privileges WHERE grantee = 'idp_ws_eraser' AND privilege_type = 'UPDATE' AND table_name IN ('schedules', 'schedule_firings', 'schedule_members') AND column_name IN ('spec', 'input', 'subject', 'tenant_id', 'held', 'call')`); rights != "<nil>" {
		t.Errorf("the eraser may write %s", rights)
	}
	if rights := s.asOwner(`SELECT coalesce(string_agg(table_name, ' '), '') FROM information_schema.table_privileges WHERE grantee = 'idp_ws_app' AND table_name = 'schedule_members' AND privilege_type = 'DELETE'`); rights != "" {
		t.Error("the app role deletes members' rows, and with them who is held")
	}
}

func (s *schedules) count(ctx context.Context, er *postgres.Eraser, role, tenant, table string) (n int, err error) {
	q := fmt.Sprintf(`SELECT count(*)::int FROM %s`, table)
	if role == "idp_ws_app" {
		err = s.store.InTenant(ctx, tenant, func(tx pgx.Tx) error { return tx.QueryRow(ctx, q).Scan(&n) })
	} else {
		err = er.InTenant(ctx, tenant, func(tx pgx.Tx) error { return tx.QueryRow(ctx, q).Scan(&n) })
	}
	return n, err
}
