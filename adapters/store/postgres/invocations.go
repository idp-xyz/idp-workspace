package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"idp-workspace/internal/canonical"
	"idp-workspace/internal/workspace"
)

const invocationCols = `id::text, workspace_id::text, subject, app, app_version, action, coalesce(item_id::text, ''), input_digest, target, status, result, error, created_at`

func scanInvocation(row pgx.Row) (*workspace.Invocation, error) {
	var v workspace.Invocation
	var target, result, perr []byte
	if err := row.Scan(&v.ID, &v.WorkspaceID, &v.Subject, &v.App, &v.AppVersion, &v.Action, &v.ItemID, &v.InputDigest, &target, &v.Status, &result, &perr, &v.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fail("NOT_FOUND", "invocation not found")
		}
		return nil, err
	}
	if err := json.Unmarshal(target, &v.Target); err != nil {
		return nil, err
	}
	if result != nil {
		v.Result = result
	}
	if perr != nil {
		v.Error = &workspace.Problem{}
		if err := json.Unmarshal(perr, v.Error); err != nil {
			return nil, err
		}
		v.Error.Message = workspace.NoAddress(v.Error.Message) // D80: records of before name the target's address; every reader comes through here
	}
	return &v, nil
}

// PriorInvocation returns the invocation recorded under subject's idempotency key, with the hash
// of the request that made it; nil when there is none.
func (s *Store) PriorInvocation(ctx context.Context, tenant, subject, key string) (*workspace.Invocation, string, error) {
	if key == "" {
		return nil, "", nil
	}
	var out *workspace.Invocation
	var hash string
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT request_sha256 FROM action_invocations WHERE subject = $1 AND idempotency_key = $2`, subject, key).Scan(&hash); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		var err error
		out, err = scanInvocation(tx.QueryRow(ctx, `SELECT `+invocationCols+` FROM action_invocations WHERE subject = $1 AND idempotency_key = $2`, subject, key))
		return err
	})
	return out, hash, err
}

// RecordInvocation stores an invocation. A concurrent request with the same key loses: the stored
// one is returned instead (replayed = true).
func (s *Store) RecordInvocation(ctx context.Context, tenant string, v workspace.Invocation, key, requestHash string) (out *workspace.Invocation, replayed bool, err error) {
	err = s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		out, replayed, err = recordInvocation(ctx, tx, tenant, v, key, requestHash)
		return err
	})
	return out, replayed, err
}

// recordInvocation is RecordInvocation in a transaction of the caller's.
func recordInvocation(ctx context.Context, tx pgx.Tx, tenant string, v workspace.Invocation, key, requestHash string) (out *workspace.Invocation, replayed bool, err error) {
	target, _ := json.Marshal(v.Target)
	var perr []byte
	if v.Error != nil { // a message may hold what the member wrote (an executionId): it is cut to what the contract's Problem holds, and what jsonb refuses goes (D92)
		perr, _ = json.Marshal(workspace.Problem{Code: v.Error.Code, Message: workspace.Shorten(strings.ReplaceAll(v.Error.Message, "\x00", ""), 2000)})
	}
	var result []byte
	if len(v.Result) > 0 {
		// the target has acted, so its answer is made storable and never refused (D92): written again, half a surrogate pair and what is no UTF-8
		// become U+FFFD, and so does a NUL
		canon, err := canonical.Canonical(v.Result)
		if err != nil {
			return nil, false, err
		}
		result = workspace.ReplaceNULs(canon)
	}
	var keyArg, itemArg any
	if key != "" {
		keyArg = key
	}
	if v.ItemID != "" {
		itemArg = v.ItemID
	}
	tag, err := tx.Exec(ctx, `INSERT INTO action_invocations (id, tenant_id, workspace_id, subject, app, app_version, action, item_id, input_digest, target, status, result, error, idempotency_key, request_sha256)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) ON CONFLICT (tenant_id, subject, idempotency_key) DO NOTHING`,
		v.ID, tenant, v.WorkspaceID, v.Subject, v.App, v.AppVersion, v.Action, itemArg, v.InputDigest, target, v.Status, result, perr, keyArg, requestHash)
	if err != nil {
		return nil, false, err
	}
	if tag.RowsAffected() == 1 {
		if err := insertRunFiles(ctx, tx, tenant, v); err != nil {
			return nil, false, err
		}
	}
	id := v.ID
	if tag.RowsAffected() == 0 {
		replayed = true
		if err := tx.QueryRow(ctx, `SELECT id::text FROM action_invocations WHERE subject = $1 AND idempotency_key = $2`, v.Subject, key).Scan(&id); err != nil {
			return nil, false, err
		}
	}
	out, err = scanInvocation(tx.QueryRow(ctx, `SELECT `+invocationCols+` FROM action_invocations WHERE id = $1`, id))
	return out, replayed, err
}

// ListInvocations lists a workspace's invocations, of one subject when given.
// InvocationByResult is the member's own succeeded host.run invocation from the workspace whose result
// names value in field ("id": the run, "threadId": the conversation) - the proof that what the shell asks
// idp-host about through the workspace was started by this member from here (D22). NOT_FOUND otherwise.
func (s *Store) InvocationByResult(ctx context.Context, tenant, workspaceID, subject, field, value string) (*workspace.Invocation, error) {
	if field != "id" && field != "threadId" {
		return nil, fail("INVALID", "unknown result field %q", field)
	}
	var out *workspace.Invocation
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		out, err = scanInvocation(tx.QueryRow(ctx, `SELECT `+invocationCols+` FROM action_invocations
			WHERE workspace_id = $1 AND subject = $2 AND status = 'succeeded' AND target->>'kind' = 'host.run' AND result->>$3 = $4
			ORDER BY created_at DESC LIMIT 1`, workspaceID, subject, field, value))
		return err
	})
	return out, err
}

// ListConversations groups the member's succeeded host.run invocations from the workspace by the thread
// their result names, newest first (D22).
func (s *Store) ListConversations(ctx context.Context, tenant, workspaceID, subject string, limit int) ([]workspace.Conversation, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []workspace.Conversation{}
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT result->>'threadId', app, action, coalesce(target->>'agent', ''), count(*)::int, min(created_at), max(created_at),
				(array_agg(result->>'id' ORDER BY created_at DESC))[1]
			FROM action_invocations
			WHERE workspace_id = $1 AND subject = $2 AND status = 'succeeded' AND target->>'kind' = 'host.run' AND coalesce(result->>'threadId', '') <> ''
			AND NOT EXISTS (SELECT 1 FROM thread_deletions d WHERE d.tenant_id = action_invocations.tenant_id AND d.subject = action_invocations.subject AND d.thread_id = action_invocations.result->>'threadId')
			GROUP BY 1, 2, 3, 4 ORDER BY max(created_at) DESC LIMIT $3`, workspaceID, subject, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c workspace.Conversation
			if err := rows.Scan(&c.ThreadID, &c.App, &c.Action, &c.Agent, &c.Runs, &c.FirstAt, &c.LastAt, &c.LastRunID); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) ListInvocations(ctx context.Context, tenant, workspaceID, subject string, limit int) ([]workspace.Invocation, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out := []workspace.Invocation{}
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+invocationCols+` FROM action_invocations WHERE workspace_id = $1 AND ($2 = '' OR subject = $2) ORDER BY created_at DESC LIMIT $3`, workspaceID, subject, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := scanInvocation(rows)
			if err != nil {
				return err
			}
			out = append(out, *v)
		}
		return rows.Err()
	})
	return out, err
}

// Gone reports whether the member's conversation (field "threadId") or run (field "id") was deleted by them: the answer is then 410, not 404
// (H6). A deletion job is the proof; the run is known through its tombstone, which names its thread.
func (s *Store) Gone(ctx context.Context, tenant, subject, field, value string) (bool, error) {
	q := `SELECT EXISTS (SELECT 1 FROM thread_deletions WHERE subject = $1 AND thread_id = $2)`
	if field == "id" {
		q = `SELECT EXISTS (SELECT 1 FROM run_tombstones t JOIN thread_deletions d ON d.thread_id = t.thread_id WHERE d.subject = $1 AND t.run = $2)`
	}
	var gone bool
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error { return tx.QueryRow(ctx, q, subject, value).Scan(&gone) })
	return gone, err
}

// insertRunFiles writes the files a host.run invocation sent with its run (D41), in the invocation's own transaction. A replayed request
// (no new invocation) writes nothing. An invocation that did not start a run has no files to write.
func insertRunFiles(ctx context.Context, tx pgx.Tx, tenant string, v workspace.Invocation) error {
	if len(v.Files) == 0 || v.Status != workspace.InvocationSucceeded || v.Target.Kind != workspace.TargetHostRun {
		return nil
	}
	var res struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(v.Result, &res) != nil || res.ID == "" {
		return nil
	}
	// H6: nothing is written for a run of a conversation that is being deleted or was; the locks and the check are the ones PutItem uses,
	// so the deletion job either sees these rows (and deletes them) or this sees its tombstone
	var thread struct {
		ID string `json:"threadId"`
	}
	_ = json.Unmarshal(v.Result, &thread)
	if thread.ID != "" {
		if err := lockThread(ctx, tx, tenant, thread.ID); err != nil {
			return err
		}
	}
	if err := lockRun(ctx, tx, tenant, res.ID); err != nil {
		return err
	}
	var gone bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM run_tombstones WHERE run = $1) OR ($2 <> '' AND EXISTS (SELECT 1 FROM thread_deletions WHERE thread_id = $2))`, res.ID, thread.ID).Scan(&gone); err != nil {
		return err
	}
	if gone {
		return nil
	}
	for _, f := range v.Files {
		if _, err := tx.Exec(ctx, `INSERT INTO run_files (tenant_id, workspace_id, run, position, subject, file_id, name, media_type) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (tenant_id, run, position) DO NOTHING`, tenant, v.WorkspaceID, res.ID, f.Position, v.Subject, f.FileID, f.Name, f.MediaType); err != nil {
			return err
		}
	}
	return nil
}

// MarkRunFiles records what the follower learned from idp-host's events about the files of a run (D41): withheld holds the ids of the files
// idp-host held back, hostUnopenable the positions of its attachment:N refs. idp-host numbers its attachments over the files it kept, so a
// position of the host is the Nth file that was not withheld; the rows keep positions as sent. Both marks are set from scratch, so the
// call can be repeated. found is false when the run has no rows (yet).
func (s *Store) MarkRunFiles(ctx context.Context, tenant, run string, withheld []string, hostUnopenable []int) (found bool, err error) {
	err = s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT position, file_id::text FROM run_files WHERE run = $1 ORDER BY position`, run)
		if err != nil {
			return err
		}
		type row struct {
			pos  int
			file string
		}
		var all []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.pos, &r.file); err != nil {
				rows.Close()
				return err
			}
			all = append(all, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(all) == 0 {
			return nil
		}
		found = true
		kept, held, open, extra := []int{}, []int{}, []int{}, []int{}
		for _, r := range all {
			if slices.Contains(withheld, r.file) {
				held = append(held, r.pos)
			} else {
				kept = append(kept, r.pos)
			}
		}
		for _, n := range hostUnopenable {
			switch {
			case n < 1:
			case n <= len(kept):
				if !slices.Contains(open, kept[n-1]) {
					open = append(open, kept[n-1])
				}
			default: // none of the files idp-host kept: a position past the end of the run's files, as the live page counts it
				if p := len(all) + n - len(kept); p <= 99 && !slices.Contains(extra, p) {
					extra = append(extra, p)
				}
			}
		}
		slices.Sort(extra)
		if len(extra) > 10 {
			extra = extra[:10]
		}
		// slices are never nil here: a NULL array would make the marks NULL and the update fail
		_, err = tx.Exec(ctx, `UPDATE run_files SET withheld = position = ANY($2::int[]), unopenable = position = ANY($3::int[]),
			unopenable_extra = CASE WHEN position = $5 THEN $4::int[]::smallint[] ELSE '{}' END WHERE run = $1`, run, held, open, extra, all[0].pos)
		return err
	})
	return found, err
}

// EarlierImages are the images the subject's runs of a conversation of the workspace were sent, newest run first and within one in the order sent, each
// file once, at most limit (D101): from the invocations that made the runs to what was sent with each (run_files) to the files as they are now, so that
// one that was deleted or has expired, or that idp-host held back, is not among them. PNG and JPEG only: idp-host shows no other.
func (s *Store) EarlierImages(ctx context.Context, tenant, workspaceID, subject, threadID string, limit int) ([]workspace.MemberFile, error) {
	if threadID == "" || limit <= 0 {
		return nil, nil
	}
	var out []workspace.MemberFile
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		// target->>'kind' = 'host.run' with the workspace, the subject and the thread is the index action_invocations_host_thread
		rows, err := tx.Query(ctx, `SELECT `+fileCols+` FROM (
				SELECT DISTINCT ON (r.file_id) r.file_id, i.created_at AS asked, r.position
				FROM action_invocations i JOIN run_files r ON r.tenant_id = i.tenant_id AND r.run = i.result->>'id' AND r.workspace_id = i.workspace_id AND r.subject = i.subject
				WHERE i.workspace_id = $1 AND i.subject = $2 AND i.status = 'succeeded' AND i.target->>'kind' = 'host.run' AND i.result->>'threadId' = $3 AND NOT r.withheld
				ORDER BY r.file_id, i.created_at DESC, r.position) sent
			JOIN member_files f ON f.id = sent.file_id JOIN workspaces w ON w.id = f.workspace_id
			WHERE f.workspace_id = $1 AND f.owner = $2 AND f.expires_at > now() AND f.media_type IN ('image/png', 'image/jpeg')
			ORDER BY sent.asked DESC, sent.position LIMIT $4`, workspaceID, subject, threadID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			f, err := scanFile(rows)
			if err != nil {
				return err
			}
			out = append(out, *f)
		}
		return rows.Err()
	})
	return out, err
}

// RunFilesOf are the files of the subject's runs of the workspace, by run, in the order sent (D41). Only the subject's own rows of that workspace are read.
func (s *Store) RunFilesOf(ctx context.Context, tenant, workspaceID, subject string, runs []string) (map[string][]workspace.RunFile, error) {
	out := map[string][]workspace.RunFile{}
	if len(runs) == 0 {
		return out, nil
	}
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT run, position, name, media_type, withheld, unopenable, unopenable_extra FROM run_files WHERE workspace_id = $3 AND subject = $1 AND run = ANY($2) ORDER BY run, position`, subject, runs, workspaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var run string
			var f workspace.RunFile
			var extra []int16
			if err := rows.Scan(&run, &f.Position, &f.Name, &f.MediaType, &f.Withheld, &f.Unopenable, &extra); err != nil {
				return err
			}
			for _, n := range extra {
				f.Extra = append(f.Extra, int(n))
			}
			out[run] = append(out[run], f)
		}
		return rows.Err()
	})
	return out, err
}
