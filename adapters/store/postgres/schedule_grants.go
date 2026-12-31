package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/internal/workspace"
)

// The offline grant of a member (ADR-0001 D129). The store keeps what is sealed and never opens it. The row of schedule_members is also the lock under
// which the member's schedules are counted, made and resumed.

// GrantRow is a member's row.
type GrantRow struct {
	Tenant, Subject           string
	State, RefusedCode        string
	GrantID                   string
	TokenSubject, SID         string
	Sealed                    []byte
	GrantedAt, ExpiresAt      *time.Time
	RefreshedAt, RefreshUntil *time.Time
	Revoke                    []Revocation
	Held                      bool
}

// Revocation is a refresh token that the identity provider has still to take back.
type Revocation struct {
	SID    string `json:"sid"`
	Sealed []byte `json:"sealed"`
}

// View is what the member is told.
func (g *GrantRow) View() workspace.ScheduleGrant {
	v := workspace.ScheduleGrant{State: g.State, Held: g.Held}
	if g.State == workspace.GrantActive {
		v.GrantedAt, v.ExpiresAt = g.GrantedAt, g.ExpiresAt
	}
	return v
}

const grantCols = `subject, state, coalesce(refused_code, ''), coalesce(grant_id::text, ''), coalesce(token_subject, ''), coalesce(sid, ''), sealed_token, granted_at, expires_at, refreshed_at, refresh_until, revoke, held`

func scanGrant(row pgx.Row, tenant string) (*GrantRow, error) {
	g := GrantRow{Tenant: tenant}
	var revoke []byte
	if err := row.Scan(&g.Subject, &g.State, &g.RefusedCode, &g.GrantID, &g.TokenSubject, &g.SID, &g.Sealed, &g.GrantedAt, &g.ExpiresAt, &g.RefreshedAt, &g.RefreshUntil, &revoke, &g.Held); err != nil {
		return nil, err
	}
	return &g, json.Unmarshal(revoke, &g.Revoke)
}

// lockMember takes the member's row for the transaction; it is made when the member has none yet.
func (s *Store) lockMember(ctx context.Context, tx pgx.Tx, tenant, subject string) (*GrantRow, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO schedule_members (tenant_id, subject, created_at, updated_at) VALUES ($1, $2, $3, $3) ON CONFLICT DO NOTHING`, tenant, subject, s.now()); err != nil {
		return nil, err
	}
	return scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM schedule_members WHERE subject = $1 FOR UPDATE`, subject), tenant)
}

// ScheduleGrant reads the member's row; one who has never used schedules has a row of zero values with the state none.
func (s *Store) ScheduleGrant(ctx context.Context, tenant, subject string) (*GrantRow, error) {
	var out *GrantRow
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		out, err = scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM schedule_members WHERE subject = $1`, subject), tenant)
		if errors.Is(err, pgx.ErrNoRows) {
			out, err = &GrantRow{Tenant: tenant, Subject: subject, State: workspace.GrantNone}, nil
		}
		return err
	})
	return out, err
}

// PendingGrant is a consent a member has started.
type PendingGrant struct {
	StateHash string
	Verifier  []byte // sealed
	ExpiresAt time.Time
}

// PutPendingGrant records a consent the member started: what has expired goes first, and past MaxPendingConnects the oldest.
func (s *Store) PutPendingGrant(ctx context.Context, tenant, subject string, p PendingGrant) error {
	if subject == "" {
		return fail("FORBIDDEN", "subject required")
	}
	return s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM schedule_grant_pending WHERE subject = $1 AND (expires_at <= $2 OR state_hash IN
			(SELECT state_hash FROM schedule_grant_pending WHERE subject = $1 ORDER BY created_at DESC, state_hash OFFSET $3))`, subject, s.now(), MaxPendingConnects-1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO schedule_grant_pending (tenant_id, subject, state_hash, sealed_verifier, created_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			tenant, subject, p.StateHash, p.Verifier, s.now(), p.ExpiresAt)
		return err
	})
}

// TakePendingGrant consumes the member's own consent with this state: it is deleted by the statement that reads it. nil when the member has none.
func (s *Store) TakePendingGrant(ctx context.Context, tenant, subject, stateHash string) (*PendingGrant, error) {
	var out *PendingGrant
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var p PendingGrant
		err := tx.QueryRow(ctx, `DELETE FROM schedule_grant_pending WHERE subject = $1 AND state_hash = $2 RETURNING state_hash, sealed_verifier, expires_at`, subject, stateHash).Scan(&p.StateHash, &p.Verifier, &p.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out = &p
		return err
	})
	return out, err
}

// NewGrant is a grant the member has just given, checked to be theirs.
type NewGrant struct {
	TokenSubject, SID string
	Sealed            []byte
	ExpiresAt         time.Time
}

// StoreGrant puts a grant in the place of the one the member had, and resumes the schedules that waited for one. The old one is revoked when it is of
// another session of the identity provider; one of the same session is only replaced, for revoking it would end the new one too.
func (s *Store) StoreGrant(ctx context.Context, tenant, subject string, n NewGrant) (*GrantRow, error) {
	var out *GrantRow
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		g, err := s.lockMember(ctx, tx, tenant, subject)
		if err != nil {
			return err
		}
		if erased, err := s.erased(ctx, tx, tenant, subject); err != nil || erased {
			return cmpErr(err, fail("CONFLICT", "an erasure of this subject was approved"))
		}
		revoke := slices.DeleteFunc(g.Revoke, func(r Revocation) bool { return r.SID == n.SID })
		if g.State == workspace.GrantActive && g.SID != n.SID {
			revoke = append(revoke, Revocation{SID: g.SID, Sealed: g.Sealed})
		}
		now, id := s.now(), NewUUID()
		if _, err := tx.Exec(ctx, `UPDATE schedule_members SET state = 'active', refused_code = NULL, grant_id = $2, token_subject = $3, sealed_token = $4, sid = $5, granted_at = $6, expires_at = $7,
			refreshed_at = $6, reminded_at = NULL, refresh_lease = NULL, refresh_until = NULL, revoke = $8, revoke_attempts = 0, revoke_after = $6, updated_at = $6 WHERE subject = $1`,
			subject, id, n.TokenSubject, n.Sealed, n.SID, now, n.ExpiresAt, revocations(revoke)); err != nil {
			return err
		}
		if g.GrantID != "" {
			if err := closeNotices(ctx, tx, `external_ref = $1`, grantRef(g.GrantID), "renewed", now); err != nil {
				return err
			}
		}
		waiting, err := schedulesOf(ctx, tx, `subject = $1 AND status = 'paused' AND paused_code = ANY($2) ORDER BY id FOR UPDATE`, subject, workspace.ScheduleResumedByGrant)
		if err != nil {
			return err
		}
		for _, sc := range waiting {
			if err := resume(ctx, tx, sc, now); err != nil {
				return err
			}
		}
		if err := Audit(ctx, tx, tenant, subject, "schedule.grant", id, map[string]any{"resumed": len(waiting)}); err != nil {
			return err
		}
		out, err = scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM schedule_members WHERE subject = $1`, subject), tenant)
		return err
	})
	return out, err
}

func revocations(r []Revocation) []byte {
	if len(r) == 0 {
		return []byte(`[]`)
	}
	raw, _ := json.Marshal(r)
	return raw
}

// cmpErr is the first error that is one.
func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// WithdrawGrant ends the use of the member's grant, at the member's wish ("stopped") or at the grant's own end ("expired"): it is refreshed no more from
// this moment, their schedules pause, and what is sealed stays until the identity provider has taken it back.
func (s *Store) WithdrawGrant(ctx context.Context, tenant, subject, why string) (*GrantRow, error) {
	var out *GrantRow
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		g, err := s.lockMember(ctx, tx, tenant, subject)
		if err != nil {
			return err
		}
		now := s.now()
		switch {
		case why == "expired" && (g.State != workspace.GrantActive || g.ExpiresAt.After(now)): // another worker did it, or the member has just given a new one
			out = g
			return nil
		case g.State == workspace.GrantActive:
			g.Revoke = append(g.Revoke, Revocation{SID: g.SID, Sealed: g.Sealed})
			if _, err := tx.Exec(ctx, `UPDATE schedule_members SET state = 'revoking', refused_code = $2, sealed_token = NULL, sid = NULL, refresh_lease = NULL, refresh_until = NULL, revoke = $3, revoke_attempts = 0, revoke_after = $4, updated_at = $4 WHERE subject = $1`,
				subject, why, revocations(g.Revoke), now); err != nil {
				return err
			}
		case g.State == workspace.GrantRefused:
			state := workspace.GrantNone
			if len(g.Revoke) > 0 {
				state = workspace.GrantRevoking
			}
			if _, err := tx.Exec(ctx, `UPDATE schedule_members SET state = $2, refused_code = $3, updated_at = $4 WHERE subject = $1`, subject, state, why, now); err != nil {
				return err
			}
		default:
			out = g
			return nil
		}
		code := workspace.PausedNoGrant
		if why == "expired" {
			code = workspace.PausedGrantExpired
		}
		where, err := pauseAll(ctx, tx, subject, code, now)
		if err != nil {
			return err
		}
		if why == "expired" {
			if err := grantNotice(ctx, tx, tenant, subject, g.GrantID, where, "Scheduled tasks are paused", workspace.ScheduleSentence(code)); err != nil {
				return err
			}
		} else if err := closeNotices(ctx, tx, `external_ref = $1`, grantRef(g.GrantID), "stopped", now); err != nil {
			return err
		}
		by := subject
		if why == "expired" {
			by = RunProducer
		}
		if err := Audit(ctx, tx, tenant, by, "schedule.grant."+why, g.GrantID, nil); err != nil {
			return err
		}
		out, err = scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM schedule_members WHERE subject = $1`, subject), tenant)
		return err
	})
	return out, err
}

// LeaseRefresh begins a refresh of the member's grant under a random mark: until the lease ends nobody else begins one. mark is "" when it was not
// given: the grant is not active, or somebody else is refreshing it (the row's RefreshUntil).
func (s *Store) LeaseRefresh(ctx context.Context, tenant, subject string, hold time.Duration) (g *GrantRow, mark string, err error) {
	err = s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		now, m := s.now(), NewUUID()
		var err error
		g, err = scanGrant(tx.QueryRow(ctx, `UPDATE schedule_members SET refresh_lease = $2, refresh_until = $3, updated_at = $4 WHERE subject = $1 AND state = 'active' AND (refresh_until IS NULL OR refresh_until <= $4)
			RETURNING `+grantCols, subject, m, now.Add(hold), now), tenant)
		if err == nil {
			mark = m
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		g, err = scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM schedule_members WHERE subject = $1`, subject), tenant)
		if errors.Is(err, pgx.ErrNoRows) {
			g, err = &GrantRow{Tenant: tenant, Subject: subject, State: workspace.GrantNone}, nil
		}
		return err
	})
	return g, mark, err
}

// StoreRefresh writes what a refresh brought (nil: the token stays as it is), only under the mark the refresh was begun with and only while the grant is
// active. false: it was withdrawn, or somebody else has taken it over.
func (s *Store) StoreRefresh(ctx context.Context, tenant, subject, mark string, sealed []byte) (bool, error) {
	return s.underRefresh(ctx, tenant, `UPDATE schedule_members SET sealed_token = coalesce($3::bytea, sealed_token), refreshed_at = $4, refresh_lease = NULL, refresh_until = NULL, updated_at = $4
		WHERE subject = $1 AND refresh_lease = $2 AND state = 'active'`, subject, mark, sealed, s.now())
}

// EndRefresh gives the lease of a refresh back that brought nothing.
func (s *Store) EndRefresh(ctx context.Context, tenant, subject, mark string) error {
	_, err := s.underRefresh(ctx, tenant, `UPDATE schedule_members SET refresh_lease = NULL, refresh_until = NULL, updated_at = $3 WHERE subject = $1 AND refresh_lease = $2`, subject, mark, s.now())
	return err
}

func (s *Store) underRefresh(ctx context.Context, tenant, q string, args ...any) (bool, error) {
	wrote := false
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, q, args...)
		wrote = err == nil && tag.RowsAffected() == 1
		return err
	})
	return wrote, err
}

// RefuseGrant writes that the identity provider takes the grant no more, under the mark of the refresh it said so to: the member's schedules pause, and they
// are told. A refusal is not an end: a provider that refuses because the account is disabled or the role is gone has the grant still, and takes it again when
// that is put right. So what is sealed waits to be revoked, as if the member had stopped it.
func (s *Store) RefuseGrant(ctx context.Context, tenant, subject, mark string) error {
	return s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		g, err := s.lockMember(ctx, tx, tenant, subject)
		if err != nil {
			return err
		}
		now := s.now()
		tag, err := tx.Exec(ctx, `UPDATE schedule_members SET state = 'refused', refused_code = 'refused', sealed_token = NULL, sid = NULL, refresh_lease = NULL, refresh_until = NULL, revoke = $4, revoke_attempts = 0, revoke_after = $3, updated_at = $3
			WHERE subject = $1 AND refresh_lease = $2 AND state = 'active'`, subject, mark, now, revocations(append(g.Revoke, Revocation{SID: g.SID, Sealed: g.Sealed})))
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		where, err := pauseAll(ctx, tx, subject, workspace.PausedGrantRefused, now)
		if err != nil {
			return err
		}
		if err := grantNotice(ctx, tx, tenant, subject, g.GrantID, where, "Scheduled tasks are paused", workspace.ScheduleSentence(workspace.PausedGrantRefused)); err != nil {
			return err
		}
		return Audit(ctx, tx, tenant, RunProducer, "schedule.grant.refused", g.GrantID, nil)
	})
}

// GrantsToRefresh are the members whose active grant was last refreshed before a moment.
func (s *Store) GrantsToRefresh(ctx context.Context, tenant string, before time.Time, limit int) ([]string, error) {
	return s.subjects(ctx, tenant, `SELECT subject FROM schedule_members WHERE state = 'active' AND refreshed_at <= $1 AND expires_at > $2 ORDER BY refreshed_at LIMIT $3`, before, s.now(), limit)
}

// GrantsExpired are the members whose grant has come to its own end.
func (s *Store) GrantsExpired(ctx context.Context, tenant string, limit int) ([]string, error) {
	return s.subjects(ctx, tenant, `SELECT subject FROM schedule_members WHERE state = 'active' AND expires_at <= $1 ORDER BY expires_at LIMIT $2`, s.now(), limit)
}

func (s *Store) subjects(ctx context.Context, tenant, q string, args ...any) ([]string, error) {
	var out []string
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return out, err
}

// RemindGrants tells the members whose grant ends within a time, once for each grant, in every workspace where they have an active schedule. A grant that
// was given for no longer than that is not spoken of.
func (s *Store) RemindGrants(ctx context.Context, tenant string, within time.Duration) error {
	return s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		now := s.now()
		rows, err := tx.Query(ctx, `UPDATE schedule_members SET reminded_at = $1, updated_at = $1 WHERE subject IN (SELECT subject FROM schedule_members
			WHERE state = 'active' AND reminded_at IS NULL AND expires_at > $1 AND expires_at <= $2 AND expires_at - granted_at > $2 - $1::timestamptz LIMIT 50 FOR UPDATE SKIP LOCKED) RETURNING `+grantCols, now, now.Add(within))
		if err != nil {
			return err
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*GrantRow, error) { return scanGrant(row, tenant) })
		if err != nil {
			return err
		}
		for _, g := range due {
			rows, err := tx.Query(ctx, `SELECT DISTINCT workspace_id::text FROM schedules WHERE subject = $1 AND status = 'active' ORDER BY 1`, g.Subject)
			if err != nil {
				return err
			}
			where, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if err := grantNotice(ctx, tx, tenant, g.Subject, g.GrantID, where, "The consent for scheduled tasks ends soon",
				"Your consent to run tasks while you are away ends on "+g.ExpiresAt.UTC().Format("2006-01-02")+". Give it again to keep them running."); err != nil {
				return err
			}
		}
		return nil
	})
}

// ClaimRevocations takes members with something to revoke; the claim lasts for hold.
func (s *Store) ClaimRevocations(ctx context.Context, tenant string, limit int, hold time.Duration) ([]*GrantRow, error) {
	var out []*GrantRow
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		now := s.now()
		rows, err := tx.Query(ctx, `UPDATE schedule_members SET revoke_after = $2 WHERE subject IN (SELECT subject FROM schedule_members
			WHERE revoke <> '[]' AND (revoke_after IS NULL OR revoke_after <= $1) ORDER BY revoke_after NULLS FIRST LIMIT $3 FOR UPDATE SKIP LOCKED) RETURNING `+grantCols, now, now.Add(hold), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*GrantRow, error) { return scanGrant(row, tenant) })
		return err
	})
	return out, err
}

// Revoked takes what the identity provider has taken back out of the member's row. With the last of it a grant that was being withdrawn is gone.
func (s *Store) Revoked(ctx context.Context, tenant, subject string, r Revocation) error {
	return s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		g, err := s.lockMember(ctx, tx, tenant, subject)
		if err != nil {
			return err
		}
		left := slices.DeleteFunc(g.Revoke, func(o Revocation) bool { return string(o.Sealed) == string(r.Sealed) })
		if len(left) == 0 && g.State == workspace.GrantRevoking {
			g.State = workspace.GrantNone
		}
		_, err = tx.Exec(ctx, `UPDATE schedule_members SET revoke = $2, state = $3, revoke_attempts = 0, updated_at = $4 WHERE subject = $1`, subject, revocations(left), g.State, s.now())
		return err
	})
}

// RevokeLater puts a revocation that did not succeed off, longer every time (30 seconds, doubling to an hour).
func (s *Store) RevokeLater(ctx context.Context, tenant, subject string) error {
	return s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE schedule_members SET revoke_attempts = revoke_attempts + 1, revoke_after = $2::timestamptz + least(interval '30 seconds' * (2 ^ least(revoke_attempts, 7)), interval '1 hour') WHERE subject = $1`, subject, s.now())
		return err
	})
}

func grantRef(grantID string) string { return "schedule-grant:" + grantID }

// grantNotice puts one inbox item about a grant into each of the workspaces; the same grant keeps the same item.
func grantNotice(ctx context.Context, tx pgx.Tx, tenant, subject, grantID string, workspaces []string, title, summary string) error {
	for _, w := range workspaces {
		if err := putNotice(ctx, tx, tenant, w, subject, grantRef(grantID), workspace.Ref{System: "external", Kind: "schedule-grant", ID: grantID}, title, summary); err != nil {
			return err
		}
	}
	return nil
}

// putNotice writes an item to the member alone. An item that was closed is left as it is: the caller names a new one when there is more to say.
func putNotice(ctx context.Context, tx pgx.Tx, tenant, workspaceID, subject, external string, ref workspace.Ref, title, summary string) error {
	in := ItemInput{ExternalRef: external, Kind: workspace.ItemNotification, Title: title, Summary: summary, Ref: ref, Assignees: workspace.Assignees{Subjects: []string{subject}}}
	if err := in.validate(); err != nil {
		return err
	}
	_, _, err := putItem(ctx, tx, tenant, workspaceID, RunProducer, in)
	var se *Error
	if errors.As(err, &se) && se.Code == "CONFLICT" {
		return nil
	}
	return err
}

// closeNotices resolves the open items of this service that a condition with one parameter names.
func closeNotices(ctx context.Context, tx pgx.Tx, where, arg, outcome string, now time.Time) error {
	res, _ := json.Marshal(workspace.Resolution{Outcome: outcome, By: RunProducer, At: now.UTC()})
	_, err := tx.Exec(ctx, `UPDATE inbox_items SET status = 'resolved', resolution = $2, version = version + 1, updated_at = now() WHERE producer = '`+RunProducer+`' AND status = 'open' AND `+where, arg, res)
	return err
}

// erased is SubjectErased in a transaction of the caller's.
func (s *Store) erased(ctx context.Context, tx pgx.Tx, tenant, subject string) (bool, error) {
	if s.Keys == nil {
		return false, nil
	}
	var erased bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM erasures WHERE subject_hmac = $1 AND status <> 'awaiting_approval')`, s.Keys.HMAC(tenant, "subject", subject)).Scan(&erased)
	return erased, err
}
