package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"idp-workspace/internal/workspace"
)

// EraserRole is the NOLOGIN group role of the erasure login. Everything that deletes or scrubs a member's content runs under it
// (migration 0009); the app role idp_ws_app is not widened.
const EraserRole = "idp_ws_eraser"

// RunProducer is the producer name of the items the run follower puts into inboxes (runs.Producer, which this package cannot import).
const RunProducer = "idp-workspace"

// Eraser is the second pool of the store: the connection of the eraser role, with the master key and the object store. It carries the
// durable deletion jobs of conversations (H6, section 7.1) and the erasure of a subject (section 7.2).
type Eraser struct {
	Pool  *pgxpool.Pool
	Keys  *Keys // nil: no credential is sealed (a deletion job then waits for the member's next request to be given one) and no erasure is made
	Now   func() time.Time
	Blobs Blobs
	// TicketKeep is how long a deleted conversation's runs stay marked as ended for file tickets: the tickets' own lifetime plus a minute.
	TicketKeep time.Duration
	// ErasureBackoff is the delay before the n-th retry of a failed erasure (default 5s doubling to 5 minutes).
	ErasureBackoff func(attempts int) time.Duration
	// PersonTypes are the entity types whose id names a person (default member, employee, user, person): only such references to an erased subject are pseudonymized.
	PersonTypes []string
	// RevokeGrant has the identity provider take back every offline grant of a subject that is still there (D129); nil = this service cannot. An erasure
	// does not end while there is one.
	RevokeGrant func(ctx context.Context, tenant, subject string) error
}

// OpenEraser connects as the eraser login and verifies the role: it must be a member of idp_ws_eraser and able to neither bypass
// row-level security nor be a superuser, and it must not be a member of the app role (the two roles stay apart).
func OpenEraser(ctx context.Context, url string, keys *Keys) (*Eraser, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	guardDial(&cfg.ConnConfig.Config)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	var super, bypass, eraser, app bool
	err = pool.QueryRow(ctx, `SELECT r.rolsuper, r.rolbypassrls, pg_has_role(current_user, $1, 'member'), pg_has_role(current_user, $2, 'member') FROM pg_roles r WHERE r.rolname = current_user`,
		EraserRole, AppRole).Scan(&super, &bypass, &eraser, &app)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("erasure database unreachable or role unknown: %w", err)
	}
	if super || bypass || !eraser || app {
		pool.Close()
		return nil, errors.New("the erasure connection must be a member of " + EraserRole + ", not a superuser, not BYPASSRLS and not a member of " + AppRole)
	}
	var version int
	if err := pool.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		pool.Close()
		return nil, fmt.Errorf("schema not migrated (run idp-workspace migrate): %w", err)
	}
	if want := latest(); version != want {
		pool.Close()
		return nil, fmt.Errorf("schema at version %d, binary needs %d (run idp-workspace migrate)", version, want)
	}
	return &Eraser{Pool: pool, Keys: keys, Now: time.Now, TicketKeep: 2 * time.Hour}, nil
}

// Close releases the pool.
func (e *Eraser) Close() { e.Pool.Close() }

func (e *Eraser) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// EnsureEraserLogin creates or updates the login role of the erasure connection (owner connection). It is a member of idp_ws_eraser only.
func EnsureEraserLogin(ctx context.Context, ownerURL, user, password string) error {
	if !identRE.MatchString(user) {
		return errors.New("invalid role name")
	}
	conn, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, user).Scan(&exists); err != nil {
		return err
	}
	verb := "CREATE"
	if exists {
		verb = "ALTER"
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`%s ROLE %s LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '%s'`, verb, user, strings.ReplaceAll(password, "'", "''"))); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, fmt.Sprintf(`GRANT %s TO %s`, EraserRole, user))
	return err
}

// InTenant runs fn in a transaction bound to the tenant (the same row-level security as the app role).
func (e *Eraser) InTenant(ctx context.Context, tenantID string, fn func(tx pgx.Tx) error) error {
	if tenantID == "" {
		return fail("FORBIDDEN", "tenant required")
	}
	return notText(pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
			return err
		}
		return fn(tx)
	}))
}

// Tenants lists the tenants (the background work visits each, bound to it).
func (e *Eraser) Tenants(ctx context.Context) ([]string, error) {
	rows, err := e.Pool.Query(ctx, `SELECT id::text FROM tenants`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---- locks ----

// lockThread and lockRun serialize the writers of an inbox item of a run with the job that tombstones and cleans: the follower holds
// the thread (when it knows it) and the run lock for the length of PutItem's transaction, the job takes them in the same order.
func lockThread(ctx context.Context, tx pgx.Tx, tenant, thread string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "ws-thread:"+tenant+":"+thread)
	return err
}

func lockRun(ctx context.Context, tx pgx.Tx, tenant, run string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "ws-run:"+tenant+":"+run)
	return err
}

// ---- deletion jobs ----

// Deletion is the durable job that deletes one conversation of a member.
type Deletion struct {
	ID        string
	Workspace string
	Subject   string
	Thread    string
	Status    string // pending | done
	Step      int    // 0 nothing, 1 runs tombstoned, 2 cleaned here, 3 idp-host has deleted (done)
	State     string // "" | retrying | awaiting_session
	Attempts  int
	LastError string
	CreatedAt time.Time
	UpdatedAt time.Time
	DoneAt    *time.Time
	Tenant    string
	Sealed    []byte
}

const deletionCols = `id::text, workspace_id::text, subject, thread_id, status, step, state, attempts, last_error, created_at, updated_at, done_at, tenant_id::text, sealed_token`

func scanDeletion(row pgx.Row) (*Deletion, error) {
	var d Deletion
	if err := row.Scan(&d.ID, &d.Workspace, &d.Subject, &d.Thread, &d.Status, &d.Step, &d.State, &d.Attempts, &d.LastError, &d.CreatedAt, &d.UpdatedAt, &d.DoneAt, &d.Tenant, &d.Sealed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fail("NOT_FOUND", "no such deletion")
		}
		return nil, err
	}
	return &d, nil
}

// View is what the member is told of the job.
func (d *Deletion) View() workspace.ConversationDeletion {
	status := "deleting"
	switch {
	case d.Status == "done":
		status = "done"
	case d.State == "awaiting_session":
		status = "awaiting_session"
	}
	return workspace.ConversationDeletion{ThreadID: d.Thread, Status: status, RequestedAt: d.CreatedAt, DoneAt: d.DoneAt}
}

// sealToken seals the member's credential for one job: bound to the tenant, the job and the subject (a sealed value moved to another row does not open).
func (e *Eraser) sealToken(tenant, jobID, subject, token string) ([]byte, error) {
	if token == "" || e.Keys == nil {
		return nil, nil
	}
	return e.Keys.Seal(tenant, "deletion-token\x00"+jobID+"\x00"+subject, []byte(token))
}

// OpenToken is the credential sealed in the job's row ("" when there is none or it does not open for this job).
func (e *Eraser) OpenToken(d *Deletion) string {
	if len(d.Sealed) == 0 || e.Keys == nil {
		return ""
	}
	plain, err := e.Keys.Open(d.Tenant, "deletion-token\x00"+d.ID+"\x00"+d.Subject, d.Sealed)
	if err != nil {
		return ""
	}
	return string(plain)
}

// CreateDeletion records the member's request to delete a conversation: one job per (member, thread), whoever asks and however
// often. A job that exists is returned as it is (created = false); one that still waits for a credential is given the new one. The
// credential is sealed here, for the job; "" (a static service credential, or none) seals nothing.
func (e *Eraser) CreateDeletion(ctx context.Context, tenant, workspaceID, subject, thread, token string) (out *Deletion, created bool, err error) {
	err = e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx, tenant, thread); err != nil {
			return err
		}
		id := NewUUID()
		sealed, err := e.sealToken(tenant, id, subject, token)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO thread_deletions (id, tenant_id, workspace_id, subject, thread_id, sealed_token) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (tenant_id, subject, thread_id) DO NOTHING`, id, tenant, workspaceID, subject, thread, sealed)
		if err != nil {
			return err
		}
		created = tag.RowsAffected() == 1
		out, err = scanDeletion(tx.QueryRow(ctx, `SELECT `+deletionCols+` FROM thread_deletions WHERE subject = $1 AND thread_id = $2`, subject, thread))
		if err != nil {
			return err
		}
		if !created && token != "" && out.Status == "pending" && out.Step < 3 {
			again, err := e.sealToken(tenant, out.ID, subject, token)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE thread_deletions SET sealed_token = coalesce($2::bytea, sealed_token), state = '', not_before = now(), updated_at = now() WHERE id = $1`, out.ID, again); err != nil {
				return err
			}
		}
		return nil
	})
	return out, created, err
}

// GetDeletion reads the member's job for a thread; NOT_FOUND when there is none.
func (e *Eraser) GetDeletion(ctx context.Context, tenant, subject, thread string) (*Deletion, error) {
	var out *Deletion
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		out, err = scanDeletion(tx.QueryRow(ctx, `SELECT `+deletionCols+` FROM thread_deletions WHERE subject = $1 AND thread_id = $2`, subject, thread))
		return err
	})
	return out, err
}

// ClaimDeletions leases the tenant's jobs that are due.
func (e *Eraser) ClaimDeletions(ctx context.Context, tenant string, limit int, lease time.Duration) ([]*Deletion, error) {
	var out []*Deletion
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE thread_deletions SET lease_until = now() + make_interval(secs => $2), updated_at = now()
			WHERE id IN (SELECT id FROM thread_deletions WHERE status = 'pending' AND not_before <= now() AND (lease_until IS NULL OR lease_until < now())
				ORDER BY not_before LIMIT $1 FOR UPDATE SKIP LOCKED)
			RETURNING `+deletionCols, limit, lease.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanDeletion(rows)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// runsOf are the runs of a member's thread: the ones the member's invocations name and the ones already tombstoned.
func runsOf(ctx context.Context, tx pgx.Tx, subject, thread string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT result->>'id' FROM action_invocations
			WHERE subject = $1 AND target->>'kind' = 'host.run' AND result->>'threadId' = $2 AND coalesce(result->>'id', '') <> ''
		UNION SELECT run FROM run_tombstones WHERE thread_id = $2`, subject, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	slices.Sort(out)
	return out, rows.Err()
}

// tombstone writes the run tombstones (idempotent), each under its run lock; the caller holds the thread lock when there is one.
func tombstone(ctx context.Context, tx pgx.Tx, tenant string, runs []string, thread, kind, ref string) error {
	for _, r := range runs {
		if err := lockRun(ctx, tx, tenant, r); err != nil {
			return err
		}
		var th any
		if thread != "" {
			th = thread
		}
		if _, err := tx.Exec(ctx, `INSERT INTO run_tombstones (tenant_id, run, thread_id, kind, ref) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (tenant_id, run) DO NOTHING`, tenant, r, th, kind, ref); err != nil {
			return err
		}
	}
	return nil
}

// TombstoneRuns is step 1 of a deletion: a Workspace-side tombstone for every run of the thread. PutItem checks it in its own
// transaction, so the run follower cannot create the item again.
func (e *Eraser) TombstoneRuns(ctx context.Context, d *Deletion) error {
	return e.InTenant(ctx, d.Tenant, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx, d.Tenant, d.Thread); err != nil {
			return err
		}
		runs, err := runsOf(ctx, tx, d.Subject, d.Thread)
		if err != nil {
			return err
		}
		if err := tombstone(ctx, tx, d.Tenant, runs, d.Thread, "deletion", d.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE thread_deletions SET step = greatest(step, 1), updated_at = now() WHERE id = $1`, d.ID)
		return err
	})
}

// HostDeleted is step 3 done, and so the job: idp-host has deleted the thread. The member's credential is not needed any more and goes.
func (e *Eraser) HostDeleted(ctx context.Context, d *Deletion) error {
	return e.InTenant(ctx, d.Tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE thread_deletions SET status = 'done', step = 3, state = '', last_error = '', sealed_token = NULL, lease_until = NULL, done_at = now(), updated_at = now() WHERE id = $1`, d.ID)
		return err
	})
}

// Retry puts a job back for later: state is "retrying" or "awaiting_session" (the credential is refused, so it is dropped).
func (e *Eraser) Retry(ctx context.Context, d *Deletion, state, reason string, delay time.Duration) error {
	if len(reason) > 200 {
		reason = reason[:200]
	}
	return e.InTenant(ctx, d.Tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE thread_deletions SET attempts = attempts + 1, state = $2, last_error = $3, not_before = now() + make_interval(secs => $4), lease_until = NULL, updated_at = now(),
			sealed_token = CASE WHEN $2 = 'awaiting_session' THEN NULL ELSE sealed_token END WHERE id = $1`, d.ID, state, reason, delay.Seconds())
		return err
	})
}

// AdoptToken gives the member's pending jobs that still need idp-host's answer a fresh credential (sealed for each job when there is a key):
// the member has just made a request, so their session is alive. It returns how many jobs it touched.
func (e *Eraser) AdoptToken(ctx context.Context, tenant, subject, token string) (int, error) {
	n := 0
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text FROM thread_deletions WHERE subject = $1 AND status = 'pending' AND step < 3 AND (state = 'awaiting_session' OR sealed_token IS NULL)`, subject)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			sealed, err := e.sealToken(tenant, id, subject, token)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE thread_deletions SET sealed_token = coalesce($2::bytea, sealed_token), state = '', not_before = now(), updated_at = now() WHERE id = $1`, id, sealed); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// PendingDeletionIDs lists the ids of the tenant's jobs that are not done.
func (e *Eraser) PendingDeletionIDs(ctx context.Context, tenant string) ([]string, error) {
	var out []string
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text FROM thread_deletions WHERE status = 'pending'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

// PendingDeletions lists the member's jobs that are not done.
func (e *Eraser) PendingDeletions(ctx context.Context, tenant, subject string) ([]*Deletion, error) {
	var out []*Deletion
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+deletionCols+` FROM thread_deletions WHERE subject = $1 AND status = 'pending' ORDER BY created_at`, subject)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanDeletion(rows)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// tombstoneInvocation is what an invocation's result becomes.
const tombstoneInvocation = `{"erased":true}`

// Clean is step 2: this workspace's own data of the conversation. One transaction (whatever fails leaves everything as it was and the
// job tries again), then the objects of the deleted files, then the mark that it is done:
//
//   - the runs are tombstoned once more (a run recorded since step 1 is caught, then its items are deleted);
//   - every inbox item that names those runs, whoever produced it and whoever it is assigned to, and its marks are deleted;
//   - the member's work contexts that name the thread (or one of those items) are deleted;
//   - the rows of what was sent with the runs (run_files, D41) are deleted;
//   - the files the runs delivered to the member are deleted (their objects follow after the commit) with the tickets' uses; the runs are
//     marked as ended;
//   - the invocations' results become a tombstone; the rows stay.
func (e *Eraser) Clean(ctx context.Context, d *Deletion) error {
	err := e.InTenant(ctx, d.Tenant, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx, d.Tenant, d.Thread); err != nil {
			return err
		}
		runs, err := runsOf(ctx, tx, d.Subject, d.Thread)
		if err != nil {
			return err
		}
		if err := tombstone(ctx, tx, d.Tenant, runs, d.Thread, "deletion", d.ID); err != nil {
			return err
		}
		refs, sources := make([]string, len(runs)), make([]string, len(runs))
		for i, r := range runs {
			refs[i], sources[i] = "run:"+r, "run:"+r
		}
		itemRows, err := tx.Query(ctx, `SELECT id::text FROM inbox_items WHERE external_ref = ANY($1) OR (ref->>'system' = 'host' AND ref->>'kind' = 'run' AND ref->>'id' = ANY($2))`, refs, runs)
		if err != nil {
			return err
		}
		var items []string
		for itemRows.Next() {
			var id string
			if err := itemRows.Scan(&id); err != nil {
				itemRows.Close()
				return err
			}
			items = append(items, id)
		}
		itemRows.Close()
		if err := itemRows.Err(); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM inbox_marks WHERE item_id = ANY($1::uuid[])`, items); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM inbox_items WHERE id = ANY($1::uuid[])`, items); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM work_contexts WHERE subject = $1 AND (context->>'thread' = $2 OR context->>'itemId' = ANY($3))`, d.Subject, d.Thread, items); err != nil {
			return err
		}
		if err := e.deleteFiles(ctx, tx, d.Tenant, d.ID, `owner = $1 AND source = ANY($2)`, d.Subject, sources); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM file_ticket_uses WHERE run = ANY($1)`, runs); err != nil {
			return err
		}
		// D41: what was sent with the runs (names and types of the member's files)
		if _, err := tx.Exec(ctx, `DELETE FROM run_files WHERE run = ANY($1)`, runs); err != nil {
			return err
		}
		if err := e.endRuns(ctx, tx, d.Tenant, runs); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE action_invocations SET result = $3::jsonb WHERE subject = $1 AND target->>'kind' = 'host.run' AND result->>'threadId' = $2`, d.Subject, d.Thread, tombstoneInvocation)
		return err
	})
	if err != nil {
		return err
	}
	if err := e.FlushObjects(ctx, d.Tenant, d.ID); err != nil {
		return err
	}
	return e.InTenant(ctx, d.Tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE thread_deletions SET step = greatest(step, 2), state = '', last_error = '', updated_at = now() WHERE id = $1`, d.ID)
		return err
	})
}

// deleteFiles deletes the rows selected by where (with its arguments) and writes a tombstone for each object they named, in the same
// transaction. The objects are deleted by FlushObjects after the commit: a row never names an object that is gone, and an object that
// cannot be deleted now is still named by a tombstone and is tried again.
func (e *Eraser) deleteFiles(ctx context.Context, tx pgx.Tx, tenant, ref, where string, args ...any) error {
	rows, err := tx.Query(ctx, `DELETE FROM member_files WHERE `+where+` RETURNING coalesce(object_key, '')`, args...)
	if err != nil {
		return err
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		if k != "" {
			keys = append(keys, k)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := tx.Exec(ctx, `INSERT INTO file_object_tombstones (tenant_id, object_key, ref) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, tenant, k, ref); err != nil {
			return err
		}
	}
	return nil
}

// FlushObjects deletes the objects that one job or erasure (ref) tombstoned, and then their tombstones. An object that is not there counts as
// deleted; any other failure leaves its tombstone for the next try and is returned, to that job or erasure only: it never looks at
// another's keys, so an object the store refuses for good holds back nobody else.
func (e *Eraser) FlushObjects(ctx context.Context, tenant, ref string) error {
	failed, err := e.flush(ctx, tenant, `ref = $1::uuid`, ref, 500)
	if err != nil {
		return err
	}
	return failed
}

// SweepObjects retries the tenant's tombstones that are left (an object the store could not delete when its job or erasure ran), best
// effort: it goes past a key that fails, and what it returns is for the log, never a reason to fail a job or an erasure. The ones tried
// longest ago go first, so a key that never goes does not starve the others.
func (e *Eraser) SweepObjects(ctx context.Context, tenant string) error {
	failed, err := e.flush(ctx, tenant, `true`, nil, 200)
	if err != nil {
		return err
	}
	return failed
}

// flush deletes up to limit tombstoned objects selected by where (one argument, or none); it returns the first object failure, and a
// database error separately. Every key is tried even after one fails, the failed ones are marked as tried.
func (e *Eraser) flush(ctx context.Context, tenant, where string, arg any, limit int) (failed error, err error) {
	var keys []string
	err = e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		args := []any{limit}
		q := `SELECT object_key FROM file_object_tombstones WHERE ` + where + ` ORDER BY tried_at NULLS FIRST, created_at LIMIT $1`
		if arg != nil {
			q = `SELECT object_key FROM file_object_tombstones WHERE ` + strings.Replace(where, "$1", "$2", 1) + ` ORDER BY tried_at NULLS FIRST, created_at LIMIT $1`
			args = append(args, arg)
		}
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			keys = append(keys, k)
		}
		return rows.Err()
	})
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	if e.Blobs == nil {
		return errors.New("a file is in the object store, which is not configured"), nil
	}
	var done, bad []string
	for _, k := range keys {
		if derr := e.Blobs.Delete(ctx, k); derr != nil { // a missing object is the store's success
			if failed == nil {
				failed = fmt.Errorf("object not deleted: %w", derr)
			}
			bad = append(bad, k)
			continue
		}
		done = append(done, k)
	}
	err = e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM file_object_tombstones WHERE object_key = ANY($1)`, done); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE file_object_tombstones SET tried_at = now() WHERE object_key = ANY($1)`, bad)
		return err
	})
	return failed, err
}

// endRuns marks runs as ended for file tickets: a ticket that has not expired yet stops working.
func (e *Eraser) endRuns(ctx context.Context, tx pgx.Tx, tenant string, runs []string) error {
	keep := e.TicketKeep
	if keep <= 0 {
		keep = 2 * time.Hour
	}
	for _, r := range runs {
		if _, err := tx.Exec(ctx, `INSERT INTO file_runs_ended (tenant_id, run, expires_at) VALUES ($1, $2, now() + make_interval(secs => $3)) ON CONFLICT (tenant_id, run) DO NOTHING`, tenant, r, keep.Seconds()); err != nil {
			return err
		}
	}
	return nil
}
