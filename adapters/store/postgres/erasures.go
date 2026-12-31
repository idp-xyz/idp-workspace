package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"idp-workspace/internal/workspace"
)

// The erasure of a subject (H6, section 7.2; platform design section 3). Membership is not touched here: that is the deactivation of
// the account, which comes first (runbook step 0).

// IdempotencyKeyRE is what an erasure request's Idempotency-Key looks like.
var IdempotencyKeyRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{8,200}$`)

// ErasedMarker is the name that replaces the subject in the rows an erasure keeps: the same in all of this erasure's rows, derived from
// the erasure and not from the subject, so it cannot be recomputed from a guessed name.
func ErasedMarker(erasureID string) string { return "erased-" + erasureID[:8] }

// ErasureDomains are the purge domains, in order; "verify" is the last.
var ErasureDomains = []string{"files", "inbox", "marks", "contexts", "connections", "jobs", "audit", "references", "invocations", "schedules", "verify"}

// MaxErasureAttempts is how many times an erasure is tried: while it still retries it is pending; after the last attempt it is failed, for good,
// with its reasons in its domains, for an operator (a new request for the subject then makes a new erasure).
const MaxErasureAttempts = 5

const erasureCols = `id::text, status, domains, requested_by, coalesce(approved_by, ''), reason_sha256, attempts, created_at, updated_at, tenant_id::text, subject_sealed`

type erasureRow struct {
	workspace.Erasure
	Tenant string
	sealed []byte
}

func scanErasure(row pgx.Row) (*erasureRow, error) {
	var e erasureRow
	var dom []byte
	if err := row.Scan(&e.ID, &e.Status, &dom, &e.RequestedBy, &e.ApprovedBy, &e.ReasonSHA256, &e.Attempts, &e.CreatedAt, &e.UpdatedAt, &e.Tenant, &e.sealed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fail("NOT_FOUND", "erasure not found")
		}
		return nil, err
	}
	e.Domains = map[string]workspace.ErasureDomain{}
	_ = json.Unmarshal(dom, &e.Domains)
	for name, d := range e.Domains { // D80: reasons recorded before name the object store's address
		d.Error = workspace.NoAddress(d.Error)
		e.Domains[name] = d
	}
	for _, d := range ErasureDomains {
		if _, ok := e.Domains[d]; !ok {
			e.Domains[d] = workspace.ErasureDomain{Status: "pending"}
		}
	}
	return &e, nil
}

func (e *Eraser) needKeys() error {
	if e.Keys == nil {
		return fail("NOT_CONFIGURED", "no erasure key is configured")
	}
	return nil
}

func sha256Hex(s string) string { return hexSHA([]byte(s)) }

// ValidSubject refuses what cannot be the subject of an erasure (the same rule in all four components): nothing after trimming Unicode
// whitespace; exactly "(none)" or "[erased]"; a prefix erased- or deleted- in any case (the markers a deletion or an erasure writes in a
// name's place); invalid UTF-8; any control character (C0, DEL, C1); more than 512 characters.
func ValidSubject(subject string) error {
	switch {
	case strings.TrimSpace(subject) == "":
		return errors.New("subject is required")
	case !utf8.ValidString(subject):
		return errors.New("subject is not valid UTF-8")
	case utf8.RuneCountInString(subject) > 512:
		return errors.New("subject is at most 512 characters")
	case subject == "(none)", subject == "[erased]":
		return errors.New("subject is a reserved name")
	}
	lower := strings.ToLower(subject)
	if strings.HasPrefix(lower, "erased-") || strings.HasPrefix(lower, "deleted-") {
		return errors.New("subject is a reserved name")
	}
	for _, r := range subject {
		if unicode.IsControl(r) {
			return errors.New("subject has control characters")
		}
	}
	return nil
}

// RequestErasure records a request. It takes no effect until another eraser approves it. It is idempotent: a subject is one erasure
// whoever asks and however often (created is false and the existing erasure comes back, in whatever state), and so is the same
// Idempotency-Key from the same requester (the same key with another request is a CONFLICT). Having nothing to erase is not an error.
// The requester cannot be the subject (CONFLICT).
func (e *Eraser) RequestErasure(ctx context.Context, tenant, subject, reason, by, idemKey string) (out *workspace.Erasure, created bool, err error) {
	if err := e.needKeys(); err != nil {
		return nil, false, err
	}
	if err := ValidSubject(subject); err != nil {
		return nil, false, fail("INVALID", "%s", err)
	}
	if strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > 500 {
		return nil, false, fail("INVALID", "reason is required (at most 500 characters)")
	}
	if !IdempotencyKeyRE.MatchString(idemKey) {
		return nil, false, fail("INVALID", "Idempotency-Key is required and must match %s", IdempotencyKeyRE.String())
	}
	if by == subject {
		return nil, false, fail("CONFLICT", "an eraser cannot erase themselves")
	}
	subjH, reqH := e.Keys.HMAC(tenant, "subject", subject), e.Keys.HMAC(tenant, "request", subject+"\x00"+reason)
	sealed, err := e.Keys.Seal(tenant, "erasure-subject", []byte(subject))
	if err != nil {
		return nil, false, err
	}
	var row *erasureRow
	err = e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		byKey := func() (*erasureRow, error) {
			var id, prev string
			if err := tx.QueryRow(ctx, `SELECT id::text, request_hmac FROM erasures WHERE requested_by = $1 AND idem_key = $2`, by, idemKey).Scan(&id, &prev); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, nil
				}
				return nil, err
			}
			if prev != reqH {
				return nil, fail("CONFLICT", "Idempotency-Key %s was used for a different request", idemKey)
			}
			return scanErasure(tx.QueryRow(ctx, `SELECT `+erasureCols+` FROM erasures WHERE id = $1`, id))
		}
		if row, err = byKey(); row != nil || err != nil {
			return err
		}
		id := NewUUID()
		tag, err := tx.Exec(ctx, `INSERT INTO erasures (id, tenant_id, requested_by, status, subject_hmac, subject_sealed, reason_sha256, idem_key, request_hmac)
			VALUES ($1, $2, $3, 'awaiting_approval', $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`, id, tenant, by, subjH, sealed, sha256Hex(reason), idemKey, reqH)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 { // the same subject, or the same key, was recorded first
			if row, err = scanErasure(tx.QueryRow(ctx, `SELECT `+erasureCols+` FROM erasures WHERE subject_hmac = $1 AND status <> 'failed'`, subjH)); err == nil {
				return nil
			} else if !isNotFound(err) {
				return err
			}
			if row, err = byKey(); row != nil || err != nil {
				return err
			}
			return fail("CONFLICT", "the request collided with another; repeat it")
		}
		created = true
		// the record of the request names no subject and no reason
		if err := Audit(ctx, tx, tenant, by, "erasure.request", id, map[string]any{"reasonSha256": sha256Hex(reason)}); err != nil {
			return err
		}
		row, err = scanErasure(tx.QueryRow(ctx, `SELECT `+erasureCols+` FROM erasures WHERE id = $1`, id))
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return &row.Erasure, created, nil
}

// ApproveErasure is the second pair of eyes: another eraser than the requester. In this transaction the subject's schedules stop and their grant is used no
// more (D129), the subject's runs get a tombstone (the run follower cannot create their items again) and the erasure becomes pending; the purge is the
// worker's. An erasure that was already approved comes back as it is; the requester approving their own is a CONFLICT.
func (e *Eraser) ApproveErasure(ctx context.Context, tenant, id, by string) (*workspace.Erasure, error) {
	if err := e.needKeys(); err != nil {
		return nil, err
	}
	if !IsUUID(id) {
		return nil, fail("NOT_FOUND", "erasure not found")
	}
	var row *erasureRow
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var status, requester string
		var sealed []byte
		if err := tx.QueryRow(ctx, `SELECT status, requested_by, subject_sealed FROM erasures WHERE id = $1 FOR UPDATE`, id).Scan(&status, &requester, &sealed); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fail("NOT_FOUND", "erasure not found")
			}
			return err
		}
		var err error
		if status != "awaiting_approval" {
			row, err = scanErasure(tx.QueryRow(ctx, `SELECT `+erasureCols+` FROM erasures WHERE id = $1`, id))
			return err
		}
		if requester == by {
			return fail("CONFLICT", "an erasure is approved by another eraser than the one who requested it")
		}
		plain, err := e.Keys.Open(tenant, "erasure-subject", sealed)
		if err != nil {
			return fmt.Errorf("the sealed subject cannot be opened: %w", err)
		}
		if by == string(plain) {
			return fail("CONFLICT", "the subject of an erasure cannot approve it")
		}
		if err := e.stopSchedules(ctx, tx, tenant, id, string(plain)); err != nil {
			return err
		}
		if err := tombstoneSubject(ctx, tx, tenant, id, string(plain)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE erasures SET status = 'pending', approved_by = $2, approved_at = now(), not_before = now(), updated_at = now() WHERE id = $1`, id, by); err != nil {
			return err
		}
		// a terminally failed erasure of this subject is taken over now, not when the request was made: a request nobody approves loses the operator nothing
		if _, err := tx.Exec(ctx, `UPDATE erasures SET subject_sealed = NULL, updated_at = now() WHERE status = 'failed' AND id <> $1 AND subject_hmac = (SELECT subject_hmac FROM erasures WHERE id = $1)`, id); err != nil {
			return err
		}
		if err := Audit(ctx, tx, tenant, by, "erasure.approve", id, map[string]any{"requestedBy": requester}); err != nil {
			return err
		}
		row, err = scanErasure(tx.QueryRow(ctx, `SELECT `+erasureCols+` FROM erasures WHERE id = $1`, id))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &row.Erasure, nil
}

// tombstoneSubject is the barrier of a subject erasure on this side: every run the subject's invocations name gets a run tombstone.
func tombstoneSubject(ctx context.Context, tx pgx.Tx, tenant, erasureID, subject string) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT result->>'id', coalesce(result->>'threadId', '') FROM action_invocations
		WHERE subject = $1 AND target->>'kind' = 'host.run' AND coalesce(result->>'id', '') <> '' ORDER BY 1`, subject)
	if err != nil {
		return err
	}
	type pair struct{ run, thread string }
	var runs []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.run, &p.thread); err != nil {
			rows.Close()
			return err
		}
		runs = append(runs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range runs {
		if err := tombstone(ctx, tx, tenant, []string{p.run}, p.thread, "erasure", erasureID); err != nil {
			return err
		}
	}
	return nil
}

// GetErasure reads one erasure of the tenant.
func (e *Eraser) GetErasure(ctx context.Context, tenant, id string) (*workspace.Erasure, error) {
	if !IsUUID(id) {
		return nil, fail("NOT_FOUND", "erasure not found")
	}
	var row *erasureRow
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		row, err = scanErasure(tx.QueryRow(ctx, `SELECT `+erasureCols+` FROM erasures WHERE id = $1`, id))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &row.Erasure, nil
}

// ListErasures lists the tenant's erasures, newest first.
func (e *Eraser) ListErasures(ctx context.Context, tenant string, limit int) ([]workspace.Erasure, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []workspace.Erasure{}
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+erasureCols+` FROM erasures ORDER BY created_at DESC LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanErasure(rows)
			if err != nil {
				return err
			}
			out = append(out, r.Erasure)
		}
		return rows.Err()
	})
	return out, err
}

// ClaimErasures leases the tenant's approved erasures that are due (pending, failed and waiting, or running with an expired lease).
func (e *Eraser) ClaimErasures(ctx context.Context, tenant string, lease time.Duration) ([]string, error) {
	var out []string
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE erasures SET status = 'running', lease_until = now() + make_interval(secs => $1), updated_at = now()
			WHERE id IN (SELECT id FROM erasures WHERE (status = 'pending' AND not_before <= now()) OR (status = 'running' AND lease_until < now())
				ORDER BY not_before LIMIT 5 FOR UPDATE SKIP LOCKED) RETURNING id::text`, lease.Seconds())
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

type purge struct {
	tenant, id, subject, marker string
}

// purgeDomain is one domain: it runs in its own transaction, together with the record of its result.
type purgeDomain struct {
	name string
	run  func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error)
}

var purgeDomains = []purgeDomain{
	{"files", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		n, err := count(ctx, tx, `SELECT count(*) FROM member_files WHERE owner = $1`, p.subject)
		if err != nil {
			return 0, err
		}
		// D41: what the subject's runs were sent with (names and types of their files) is theirs and goes with them
		sent, err := tx.Exec(ctx, `DELETE FROM run_files WHERE subject = $1`, p.subject)
		if err != nil {
			return 0, err
		}
		n += int(sent.RowsAffected())
		if err := e.deleteFiles(ctx, tx, p.tenant, p.id, `owner = $1`, p.subject); err != nil {
			return 0, err
		}
		// what the subject's runs left of file tickets: their uses go, and the runs are marked as ended
		runs, err := erasureRuns(ctx, tx, p.id)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM file_ticket_uses WHERE run = ANY($1)`, runs); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM run_files WHERE run = ANY($1)`, runs); err != nil {
			return 0, err
		}
		return n, e.endRuns(ctx, tx, p.tenant, runs)
	}},
	{"inbox", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		// an item that is only the subject's (nobody else is assigned: no other subject, no role): its words go, and the assignee is the marker; an item shared with
		// others only loses the subject from its assignees
		tag, err := tx.Exec(ctx, `UPDATE inbox_items SET title = '[erased]', summary = '', sources = NULL, unverified_citations = NULL, knowledge_sources = NULL, unlisted_citations = NULL,
				resolution = CASE WHEN resolution IS NULL THEN NULL ELSE resolution - 'note' END, entities = '[]', actions = '[]', assignee_subjects = ARRAY[$2::text], version = version + 1, updated_at = now()
			WHERE assignee_subjects = ARRAY[$1::text] AND cardinality(assignee_roles) = 0`, p.subject, p.marker)
		if err != nil {
			return 0, err
		}
		shared, err := tx.Exec(ctx, `UPDATE inbox_items SET assignee_subjects = array_replace(assignee_subjects, $1::text, $2::text), version = version + 1, updated_at = now() WHERE $1::text = ANY(assignee_subjects)`, p.subject, p.marker)
		return int(tag.RowsAffected() + shared.RowsAffected()), err
	}},
	{"marks", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		tag, err := tx.Exec(ctx, `DELETE FROM inbox_marks WHERE subject = $1`, p.subject)
		return int(tag.RowsAffected()), err
	}},
	{"contexts", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		// the row is keyed by the subject, so it goes (a scrubbed row would still name them)
		tag, err := tx.Exec(ctx, `DELETE FROM work_contexts WHERE subject = $1`, p.subject)
		return int(tag.RowsAffected()), err
	}},
	{"connections", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		tag, err := tx.Exec(ctx, `DELETE FROM connection_pending WHERE subject = $1`, p.subject)
		return int(tag.RowsAffected()), err
	}},
	{"jobs", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		// the deletion jobs of the subject's conversations name them; the run tombstones name no one and stay
		tag, err := tx.Exec(ctx, `DELETE FROM thread_deletions WHERE subject = $1`, p.subject)
		return int(tag.RowsAffected()), err
	}},
	{"audit", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		// member.put and member.remove name the member in their detail and resource; whatever the subject did is theirs no more
		a, err := tx.Exec(ctx, `UPDATE audit_events SET detail = jsonb_set(detail, '{subject}', to_jsonb($2::text)) WHERE action IN ('member.put', 'member.remove') AND detail->>'subject' = $1`, p.subject, p.marker)
		if err != nil {
			return 0, err
		}
		b, err := tx.Exec(ctx, `UPDATE audit_events SET subject = $2 WHERE subject = $1`, p.subject, p.marker)
		if err != nil {
			return 0, err
		}
		c, err := tx.Exec(ctx, `UPDATE audit_events SET resource_id = $2 WHERE resource_id = $1`, p.subject, p.marker)
		return int(a.RowsAffected() + b.RowsAffected() + c.RowsAffected()), err
	}},
	{"references", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		// other members' rows that name the subject as a person in a field known to hold one keep their content and name the marker instead:
		// the principal keys of an audit detail, of an invocation's target and of an item's resolution, and the entity references whose type is
		// a person type. Nothing else is rewritten (an id such as 1001 may be an order number): see VerifyNotCovered
		total := 0
		types := e.personTypes()
		for _, c := range []struct{ table, column, extra string }{
			{"audit_events", "detail", ""},
			{"action_invocations", "target", ""},
			{"inbox_items", "resolution", ""},
		} {
			tag, err := tx.Exec(ctx, `UPDATE `+c.table+` SET `+c.column+` = erase_json_replace_keys(`+c.column+`, $3::text[], $1, $2)`+c.extra+`
				WHERE `+c.column+` IS NOT NULL AND erase_json_has_key(`+c.column+`, $3::text[], $1)`, p.subject, p.marker, PrincipalKeys)
			if err != nil {
				return 0, err
			}
			total += int(tag.RowsAffected())
		}
		tag, err := tx.Exec(ctx, `UPDATE inbox_items SET entities = erase_entity_refs(entities, $3::text[], $1, $2), version = version + 1, updated_at = now() WHERE erase_has_entity(entities, $3::text[], $1)`, p.subject, p.marker, types)
		if err != nil {
			return 0, err
		}
		total += int(tag.RowsAffected())
		tag, err = tx.Exec(ctx, `UPDATE work_contexts SET context = jsonb_set(context, '{entities}', erase_entity_refs(context->'entities', $3::text[], $1, $2)), version = version + 1, updated_at = now()
			WHERE erase_has_entity(context->'entities', $3::text[], $1)`, p.subject, p.marker, types)
		if err != nil {
			return 0, err
		}
		return total + int(tag.RowsAffected()), nil
	}},
	{"invocations", func(ctx context.Context, e *Eraser, tx pgx.Tx, p *purge) (int, error) {
		// the target's answers (a run's reference, a webhook's body, an error's message) become a tombstone; the digests, the idempotency key
		// and the request hash could confirm a guessed request and go too; the row stays, as the marker's
		tag, err := tx.Exec(ctx, `UPDATE action_invocations SET subject = $2, input_digest = 'erased', request_sha256 = 'erased', idempotency_key = NULL,
			result = CASE WHEN result IS NULL THEN NULL ELSE $3::jsonb END,
			error = CASE WHEN error IS NULL THEN NULL ELSE jsonb_build_object('code', coalesce(error->>'code', ''), 'message', '[erased]') END
			WHERE subject = $1`, p.subject, p.marker, tombstoneInvocation)
		return int(tag.RowsAffected()), err
	}},
	{"schedules", purgeSchedulesOf},
}

// verifyExcluded are the tables the verification does not read, and why: the record of the processing (an HMAC), the memberships (they
// end with the account, runbook step 0), and the administrators' records of what they configured (published, installed, created: the
// accountability records of the design's section 9, kept with their retention). Every other table of the database is read.
var verifyExcluded = map[string]bool{"erasures": true, "schema_migrations": true, "tenants": true, "workspace_members": true, "workspaces": true, "installations": true, "app_releases": true}

// PrincipalKeys are the JSON keys that name a principal in what this workspace writes: the audit details (subject), a resolution (by), and
// the usual names a producer or an app uses for who did something. The value of one of these keys that equals the subject is a reference
// to them.
var PrincipalKeys = []string{"subject", "member", "actor", "by", "requestedBy", "approvedBy", "owner", "user"}

// DefaultPersonTypes are the entity types whose id names a person, unless configured otherwise.
var DefaultPersonTypes = []string{"member", "employee", "user", "person"}

func (e *Eraser) personTypes() []string {
	if len(e.PersonTypes) > 0 {
		return e.PersonTypes
	}
	return DefaultPersonTypes
}

// VerifyNotCovered is what the verification does not look for, and the purge does not rewrite: a mention of the subject in free text inside
// someone else's content (the title or summary of another member's item); the subject's id as the id of an entity whose type is not a
// person type, as a value under a key that is not a principal key, as a key, or anywhere else in a producer's or an app's payload (an item's
// actions, a ref, a webhook body); a person-type entity only counts for the types that are configured. Those are other members' business
// data, which the erasure does not change.
const VerifyNotCovered = "free-text mentions; the id as a non-person entity, as a value under a non-principal key, as a key, or elsewhere in a payload"

// verifySubject looks for the subject in the places that can hold it. In every table of the public schema that is not excluded, as the
// catalog lists them: a text column equal to it, a text array holding it. In JSON, only the fields that name a person: the principal keys
// of an audit detail, an invocation's target and an item's resolution, and the person-type entities of an item and of a work context.
// A table it cannot read is an error, not a pass. It returns "table.column(rows)" for each place it finds the subject, never a value.
func verifySubject(ctx context.Context, tx pgx.Tx, subject string, personTypes []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT c.relname, a.attname, t.typname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped JOIN pg_type t ON t.oid = a.atttypid
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND t.typname IN ('text', 'varchar', 'bpchar', '_text', '_varchar') ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	type probe struct {
		table, column, cond string
		args                []any
	}
	var probes []probe
	for rows.Next() {
		var table, name, typ string
		if err := rows.Scan(&table, &name, &typ); err != nil {
			rows.Close()
			return nil, err
		}
		if verifyExcluded[table] {
			continue
		}
		cond := `"` + name + `" = $1`
		if typ == "_text" || typ == "_varchar" {
			cond = `$1 = ANY("` + name + `")`
		}
		probes = append(probes, probe{table, name, cond, []any{subject}})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, j := range []struct{ table, column string }{{"audit_events", "detail"}, {"action_invocations", "target"}, {"inbox_items", "resolution"}} {
		probes = append(probes, probe{j.table, j.column, `erase_json_has_key("` + j.column + `", $2::text[], $1)`, []any{subject, PrincipalKeys}})
	}
	probes = append(probes, probe{"inbox_items", "entities", `erase_has_entity(entities, $2::text[], $1)`, []any{subject, personTypes}},
		probe{"work_contexts", "context.entities", `erase_has_entity(context->'entities', $2::text[], $1)`, []any{subject, personTypes}})
	var found []string
	for _, pr := range probes {
		// a savepoint per probe: a table the role cannot read is reported by name
		if _, err := tx.Exec(ctx, `SAVEPOINT verify_col`); err != nil {
			return nil, err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM "`+pr.table+`" WHERE `+pr.cond, pr.args...).Scan(&n); err != nil {
			var pg *pgconn.PgError
			code := ""
			if errors.As(err, &pg) {
				code = pg.Code
			}
			_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT verify_col`)
			return nil, fmt.Errorf("the verification cannot read %s.%s (%s)", pr.table, pr.column, code)
		}
		_, _ = tx.Exec(ctx, `RELEASE SAVEPOINT verify_col`)
		if n > 0 {
			found = append(found, fmt.Sprintf("%s.%s(%d)", pr.table, pr.column, n))
		}
	}
	return found, nil
}

func count(ctx context.Context, tx pgx.Tx, q string, args ...any) (int, error) {
	var n int
	err := tx.QueryRow(ctx, q, args...).Scan(&n)
	return n, err
}

func erasureRuns(ctx context.Context, tx pgx.Tx, id string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT run FROM run_tombstones WHERE ref = $1`, id)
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
	return out, rows.Err()
}

func setDomain(ctx context.Context, tx pgx.Tx, id, name string, d workspace.ErasureDomain) error {
	raw, _ := json.Marshal(d)
	_, err := tx.Exec(ctx, `UPDATE erasures SET domains = domains || jsonb_build_object($2::text, $3::jsonb), updated_at = now() WHERE id = $1`, id, name, raw)
	return err
}

// safeError is an error as a record keeps it and GET /api/v1/erasures tells it: no row values (a database error can quote the row it refused), and no
// address (D80: a request the object store did not answer names its URL; the worker's log has it).
func safeError(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return "SQLSTATE " + pg.Code + " " + pg.ConstraintName
	}
	s := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) {
		s = strings.Replace(s, ue.Error(), "unreachable", 1)
	}
	if s = workspace.NoAddress(s); len(s) > 160 {
		s = strings.ToValidUTF8(s[:160], "")
	}
	return s
}

// PurgeErasure runs one claimed erasure: each domain in its own transaction (the domain's result is recorded in the same one), then the
// verification. A domain that is already done is skipped, so a purge that was interrupted goes on where it stopped. On failure the erasure
// is "failed" and the worker tries again later; when the verification finds the subject nowhere the erasure is "verified" and the sealed
// subject is gone from the record.
func (e *Eraser) PurgeErasure(ctx context.Context, tenant, id string) error {
	row, err := e.readErasure(ctx, tenant, id)
	if err != nil {
		return err
	}
	if row.Status != "running" {
		return nil
	}
	plain, err := e.Keys.Open(tenant, "erasure-subject", row.sealed)
	if err != nil {
		return e.failErasure(ctx, tenant, id, "files", fmt.Errorf("the sealed subject cannot be opened"))
	}
	p := &purge{tenant: tenant, id: id, subject: string(plain), marker: ErasedMarker(id)}
	for _, dom := range purgeDomains {
		if row.Domains[dom.name].Status == "done" {
			continue
		}
		var err error
		if dom.name == "schedules" { // nothing is locked while the identity provider is asked
			err = e.revokeGrants(ctx, p)
		}
		if err != nil {
			return e.failErasure(ctx, tenant, id, dom.name, err)
		}
		err = e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
			n, err := dom.run(ctx, e, tx, p)
			if err != nil {
				return err
			}
			at := e.now().UTC()
			return setDomain(ctx, tx, id, dom.name, workspace.ErasureDomain{Status: "done", Rows: n, At: &at})
		})
		if err != nil {
			return e.failErasure(ctx, tenant, id, dom.name, err)
		}
	}
	// the objects of the deleted files go before the verification (a failed delete fails the erasure here, and the tombstones stay)
	if err := e.FlushObjects(ctx, tenant, id); err != nil {
		return e.failErasure(ctx, tenant, id, "files", err)
	}
	// verification: the subject's id is nowhere in what is left (structured fields; see VerifyNotCovered for what it does not look for)
	var found []string
	err = e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		found, err = verifySubject(ctx, tx, p.subject, e.personTypes())
		return err
	})
	if err != nil {
		return e.failErasure(ctx, tenant, id, "verify", err)
	}
	if len(found) > 0 {
		return e.failErasure(ctx, tenant, id, "verify", errors.New("the subject is still in "+strings.Join(found, ", ")))
	}
	return e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		at := e.now().UTC()
		if err := setDomain(ctx, tx, id, "verify", workspace.ErasureDomain{Status: "done", At: &at}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE erasures SET status = 'verified', subject_sealed = NULL, verified_at = now(), lease_until = NULL, updated_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		return Audit(ctx, tx, tenant, "idp-workspace", "erasure.verified", id, nil)
	})
}

func (e *Eraser) readErasure(ctx context.Context, tenant, id string) (*erasureRow, error) {
	var row *erasureRow
	err := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		row, err = scanErasure(tx.QueryRow(ctx, `SELECT `+erasureCols+` FROM erasures WHERE id = $1`, id))
		return err
	})
	return row, err
}

func (e *Eraser) failErasure(ctx context.Context, tenant, id, domain string, cause error) error {
	werr := e.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		failed := workspace.ErasureDomain{Status: "failed", Error: safeError(cause)}
		if domain == "verify" {
			// the subject is still somewhere: everything is purged again on the next attempt, not only the verification
			raw, _ := json.Marshal(failed)
			if _, err := tx.Exec(ctx, `UPDATE erasures SET domains = jsonb_build_object('verify', $2::jsonb) WHERE id = $1`, id, raw); err != nil {
				return err
			}
		} else if err := setDomain(ctx, tx, id, domain, failed); err != nil {
			return err
		}
		var attempts int
		if err := tx.QueryRow(ctx, `SELECT attempts FROM erasures WHERE id = $1 FOR UPDATE`, id).Scan(&attempts); err != nil {
			return err
		}
		delay := 5 * time.Second << min(attempts, 6)
		if e.ErasureBackoff != nil {
			delay = e.ErasureBackoff(attempts)
		}
		delay = min(delay, 5*time.Minute)
		// still trying: pending, with the attempts, the next time and the reasons in its domains; after the last attempt: failed, for good
		next := "pending"
		if attempts+1 >= MaxErasureAttempts {
			next = "failed"
		}
		_, err := tx.Exec(ctx, `UPDATE erasures SET status = $3, attempts = attempts + 1, lease_until = NULL, not_before = now() + make_interval(secs => $2), updated_at = now() WHERE id = $1`, id, delay.Seconds(), next)
		return err
	})
	if werr != nil {
		return werr
	}
	return cause
}

// SubjectErased reports whether an approved erasure exists for the subject: from then on the subject starts nothing new in this
// workspace (their account is deactivated first, so this is the second fence). It is the app role's read.
func (s *Store) SubjectErased(ctx context.Context, tenant, subject string) (bool, error) {
	if s.Keys == nil {
		return false, nil
	}
	var erased bool
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) (err error) {
		erased, err = s.erased(ctx, tx, tenant, subject)
		return err
	})
	return erased, err
}
