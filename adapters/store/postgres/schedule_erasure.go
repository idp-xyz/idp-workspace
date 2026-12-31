package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"idp-workspace/internal/workspace"
)

// What the erasure of a subject does to their schedules (D129 to D131). Another member's schedule that speaks of the subject is that member's: its name
// and its words are neither searched nor changed (VerifyNotCovered).

// stopSchedules is part of the approval: from its commit the subject's grant is refreshed no more, nothing of theirs is started, and a worker that has one
// of their firings finds that it is not its any more. The run ids of the ones that are open get a tombstone: idp-host may have a run that no invocation
// names yet.
func (e *Eraser) stopSchedules(ctx context.Context, tx pgx.Tx, tenant, erasureID, subject string) error {
	now := e.now()
	g, err := scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM schedule_members WHERE subject = $1 FOR UPDATE`, subject), tenant)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil {
		if g.State == workspace.GrantActive {
			g.Revoke = append(g.Revoke, Revocation{SID: g.SID, Sealed: g.Sealed})
		}
		state := workspace.GrantNone
		if len(g.Revoke) > 0 {
			state = workspace.GrantRevoking
		}
		if _, err := tx.Exec(ctx, `UPDATE schedule_members SET state = $2, refused_code = 'erased', sealed_token = NULL, sid = NULL, refresh_lease = NULL, refresh_until = NULL, revoke = $3, revoke_attempts = 0, revoke_after = $4, updated_at = $4
			WHERE subject = $1`, subject, state, revocations(g.Revoke), now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE schedules SET status = 'paused', paused_code = 'erased', next_due = NULL, updated_at = $2 WHERE subject = $1`, subject, now); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `UPDATE schedule_firings SET status = CASE WHEN status = 'due' THEN 'skipped' ELSE 'failed' END, code = 'erased', lease_token = NULL, lease_until = NULL, ended_at = $2, updated_at = $2
		WHERE subject = $1 AND status IN ('due', 'starting', 'running') RETURNING run_id, thread_id`, subject, now)
	if err != nil {
		return err
	}
	open, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Run, Thread string }])
	if err != nil {
		return err
	}
	for _, r := range open {
		if err := tombstone(ctx, tx, tenant, []string{r.Run}, r.Thread, "erasure", erasureID); err != nil {
			return err
		}
	}
	return nil
}

// revokeGrants has the identity provider take back what the subject granted. While it has not, the erasure is not done: a grant that nobody holds any more
// would still be one.
func (e *Eraser) revokeGrants(ctx context.Context, p *purge) error {
	left, err := e.grantsLeft(ctx, p)
	if err != nil || left == 0 {
		return err
	}
	if e.RevokeGrant == nil {
		return errors.New("the subject's offline grant cannot be taken back: the settings of the scheduled runs are not there")
	}
	return e.RevokeGrant(ctx, p.tenant, p.subject)
}

const grantsLeft = `SELECT coalesce(sum(jsonb_array_length(revoke) + CASE WHEN sealed_token IS NULL THEN 0 ELSE 1 END), 0)::int FROM schedule_members WHERE subject = $1`

func (e *Eraser) grantsLeft(ctx context.Context, p *purge) (n int, err error) {
	err = e.InTenant(ctx, p.tenant, func(tx pgx.Tx) error {
		n, err = count(ctx, tx, grantsLeft, p.subject)
		return err
	})
	return n, err
}

// purgeSchedulesOf deletes what the subject had: their schedules and firings, a consent they began, and their row, once no grant is left in it.
func purgeSchedulesOf(ctx context.Context, _ *Eraser, tx pgx.Tx, p *purge) (int, error) {
	if left, err := count(ctx, tx, grantsLeft, p.subject); err != nil {
		return 0, err
	} else if left > 0 {
		return 0, fmt.Errorf("%d offline grants of the subject are not taken back yet", left)
	}
	total := 0
	for _, table := range []string{"schedule_firings", "schedules", "schedule_grant_pending", "schedule_members"} {
		tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE subject = $1`, p.subject)
		if err != nil {
			return 0, err
		}
		total += int(tag.RowsAffected())
	}
	return total, nil
}
