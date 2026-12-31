package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"idp-workspace/internal/workspace"
)

// Schedules and their firings (ADR-0001 D130, D131). Times are the store's clock (Store.Now), given to every statement, so that a test can move it.
//
// The locks are always taken in this order: the tenant's (an advisory lock, only where the tenant is counted), the member's row, the schedule, the firing,
// the conversation and the run, the inbox item.

// ScheduleLimits are the bounds of D131; every one is at least 1.
type ScheduleLimits struct {
	PerMember          int // active schedules of a member, those that wait for a consent included
	StartsPerDay       int // runs of a member within 24 hours
	StartsPerTenantDay int
	ActivePerMember    int // runs of a member at the same time, those that wait for a confirmation included
	ActivePerTenant    int
}

// DefaultScheduleLimits are the limits without a setting.
var DefaultScheduleLimits = ScheduleLimits{PerMember: 10, StartsPerDay: 24, StartsPerTenantDay: 200, ActivePerMember: 2, ActivePerTenant: 5}

const (
	// maxPausedFailures is how many failed runs in a row pause a schedule.
	maxPausedFailures = 3
	// maxSchedulesKept bounds what one member keeps, the paused ones included.
	maxSchedulesKept = 100
	scheduleDay      = 24 * time.Hour
)

type scheduleSpec struct {
	Name  string                 `json:"name"`
	Input string                 `json:"input"` // JSON text, as it was written
	Rule  workspace.ScheduleRule `json:"rule"`
}

func (sp scheduleSpec) raw() []byte {
	b, _ := json.Marshal(sp)
	return b
}

type scheduleRow struct {
	workspace.Schedule
	Tenant, Subject string
	Notice          string
}

const scheduleCols = `s.id::text, s.tenant_id::text, s.workspace_id::text, s.subject, s.app, s.action, s.spec, s.status, coalesce(s.paused_code, ''), s.next_due, s.failures, coalesce(s.notice::text, ''), s.version, s.created_at, s.updated_at`

func scanSchedule(row pgx.Row) (*scheduleRow, error) {
	var r scheduleRow
	var raw []byte
	if err := row.Scan(&r.ID, &r.Tenant, &r.WorkspaceID, &r.Subject, &r.App, &r.Action, &raw, &r.Status, &r.PausedCode, &r.NextDue, &r.Failures, &r.Notice, &r.Version, &r.CreatedAt, &r.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fail("NOT_FOUND", "schedule not found")
		}
		return nil, err
	}
	var sp scheduleSpec
	if err := json.Unmarshal(raw, &sp); err != nil {
		return nil, err
	}
	r.Name, r.Input, r.Rule = sp.Name, json.RawMessage(sp.Input), sp.Rule
	return &r, nil
}

func (r *scheduleRow) spec() []byte {
	return scheduleSpec{Name: r.Name, Input: string(r.Input), Rule: r.Rule}.raw()
}

func schedulesOf(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]*scheduleRow, error) {
	rows, err := tx.Query(ctx, `SELECT `+scheduleCols+` FROM schedules s WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*scheduleRow, error) { return scanSchedule(row) })
}

// resume makes a schedule active again, from now on: what was due while it was paused is neither made up for nor spoken of.
func resume(ctx context.Context, tx pgx.Tx, sc *scheduleRow, now time.Time) error {
	next := sc.Rule.Next(now)
	if next.IsZero() {
		return fail("INVALID", "the schedule's times are not valid any more")
	}
	_, err := tx.Exec(ctx, `UPDATE schedules SET status = 'active', paused_code = NULL, next_due = $2, version = version + 1, updated_at = $3 WHERE id = $1`, sc.ID, next, now)
	return err
}

// pauseAll pauses the member's active schedules, and says in which workspaces.
func pauseAll(ctx context.Context, tx pgx.Tx, subject, code string, now time.Time) ([]string, error) {
	paused, err := schedulesOf(ctx, tx, `subject = $1 AND status = 'active' ORDER BY id FOR UPDATE`, subject)
	if err != nil {
		return nil, err
	}
	var where []string
	for _, sc := range paused {
		if !slices.Contains(where, sc.WorkspaceID) {
			where = append(where, sc.WorkspaceID)
		}
	}
	_, err = tx.Exec(ctx, `UPDATE schedules SET status = 'paused', paused_code = $2, next_due = NULL, version = version + 1, updated_at = $3 WHERE subject = $1 AND status = 'active'`, subject, code, now)
	return where, err
}

// NewSchedule is what a member asks for, checked by the caller.
type NewSchedule struct {
	WorkspaceID, Subject, App, Action, Name string
	Input                                   json.RawMessage
	Rule                                    workspace.ScheduleRule
	Idem, Request                           string // SHA-256 of the Idempotency-Key ("" when there is none) and of the request
}

// counted is the condition of the schedules that count as active: a consent makes those that wait for one active at once.
const counted = `(status = 'active' OR paused_code IN ('` + workspace.PausedNoGrant + `', '` + workspace.PausedGrantRefused + `', '` + workspace.PausedGrantExpired + `'))`

func (s *Store) roomForOne(ctx context.Context, tx pgx.Tx, g *GrantRow, limits ScheduleLimits) error {
	if g.Held {
		return fail("SCHEDULES_HELD", "an administrator has stopped your scheduled tasks")
	}
	n, err := count(ctx, tx, `SELECT count(*) FROM schedules WHERE subject = $1 AND `+counted, g.Subject)
	if err == nil && n >= limits.PerMember {
		return fail("SCHEDULE_LIMIT", "you have %d active schedules, which is the most there can be", n)
	}
	return err
}

// CreateSchedule makes a schedule. Without a grant it is made all the same, and waits for one. The same Idempotency-Key gives the same schedule again.
func (s *Store) CreateSchedule(ctx context.Context, tenant string, n NewSchedule, limits ScheduleLimits) (out *workspace.Schedule, replayed bool, err error) {
	err = s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		g, err := s.lockMember(ctx, tx, tenant, n.Subject)
		if err != nil {
			return err
		}
		if n.Idem != "" {
			if out, err = priorSchedule(ctx, tx, n.WorkspaceID, n.Subject, n.Idem, n.Request); err != nil || out != nil {
				replayed = out != nil
				return err
			}
		}
		if erased, err := s.erased(ctx, tx, tenant, n.Subject); err != nil || erased {
			return cmpErr(err, fail("SUBJECT_ERASED", "an erasure of this subject was approved"))
		}
		if err := s.roomForOne(ctx, tx, g, limits); err != nil {
			return err
		}
		kept, err := count(ctx, tx, `SELECT count(*) FROM schedules WHERE subject = $1`, n.Subject)
		if err != nil {
			return err
		}
		if kept >= maxSchedulesKept {
			return fail("SCHEDULE_LIMIT", "you have %d schedules, the paused ones included; delete one first", kept)
		}
		now, id := s.now(), NewUUID()
		status, code, next := workspace.ScheduleActive, any(nil), any(n.Rule.Next(now))
		if g.State != workspace.GrantActive {
			status, code, next = workspace.SchedulePaused, workspace.PausedNoGrant, nil
		}
		var idem any
		if n.Idem != "" {
			idem = n.Idem
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schedules (id, tenant_id, workspace_id, subject, app, action, spec, status, paused_code, next_due, idem, request, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13)`, id, tenant, n.WorkspaceID, n.Subject, n.App, n.Action,
			scheduleSpec{Name: n.Name, Input: string(n.Input), Rule: n.Rule}.raw(), status, code, next, idem, n.Request, now); err != nil {
			return err
		}
		if err := Audit(ctx, tx, tenant, n.Subject, "schedule.create", id, map[string]any{"app": n.App, "action": n.Action, "status": status}); err != nil {
			return err
		}
		out, err = readSchedule(ctx, tx, n.WorkspaceID, n.Subject, id)
		return err
	})
	return out, replayed, err
}

// PriorSchedule is the schedule an Idempotency-Key has made already; nil when it has made none.
func (s *Store) PriorSchedule(ctx context.Context, tenant, workspaceID, subject, idem, request string) (out *workspace.Schedule, err error) {
	if idem == "" {
		return nil, nil
	}
	err = s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		out, err = priorSchedule(ctx, tx, workspaceID, subject, idem, request)
		return err
	})
	return out, err
}

func priorSchedule(ctx context.Context, tx pgx.Tx, workspaceID, subject, idem, request string) (*workspace.Schedule, error) {
	var id, was string
	switch err := tx.QueryRow(ctx, `SELECT id::text, request FROM schedules WHERE subject = $1 AND idem = $2`, subject, idem).Scan(&id, &was); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	case was != request:
		return nil, fail("CONFLICT", "the Idempotency-Key was used for a different request")
	}
	return readSchedule(ctx, tx, workspaceID, subject, id)
}

func readSchedule(ctx context.Context, tx pgx.Tx, workspaceID, subject, id string) (*workspace.Schedule, error) {
	r, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM schedules s WHERE id = $1 AND workspace_id = $2 AND subject = $3`, id, workspaceID, subject))
	if err != nil {
		return nil, err
	}
	last, err := firingsOf(ctx, tx, `schedule_id = $1 ORDER BY due_at DESC LIMIT 1`, id)
	if err != nil {
		return nil, err
	}
	if len(last) > 0 {
		r.Last = last[0].view()
	}
	return &r.Schedule, nil
}

// ListSchedules lists the member's schedules in a workspace, the oldest first.
func (s *Store) ListSchedules(ctx context.Context, tenant, workspaceID, subject string) ([]workspace.Schedule, error) {
	out := []workspace.Schedule{}
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		all, err := schedulesOf(ctx, tx, `workspace_id = $1 AND subject = $2 ORDER BY created_at, id`, workspaceID, subject)
		if err != nil || len(all) == 0 {
			return err
		}
		ids := make([]string, len(all))
		for i, r := range all {
			ids[i] = r.ID
		}
		last, err := firingsOf(ctx, tx, `id IN (SELECT DISTINCT ON (schedule_id) id FROM schedule_firings WHERE schedule_id = ANY($1::uuid[]) ORDER BY schedule_id, due_at DESC)`, ids)
		if err != nil {
			return err
		}
		for _, r := range all {
			for _, f := range last {
				if f.ScheduleID == r.ID {
					r.Last = f.view()
				}
			}
			out = append(out, r.Schedule)
		}
		return nil
	})
	return out, err
}

// GetSchedule reads one of the member's schedules.
func (s *Store) GetSchedule(ctx context.Context, tenant, workspaceID, subject, id string) (*workspace.Schedule, error) {
	if !IsUUID(id) {
		return nil, fail("NOT_FOUND", "schedule not found")
	}
	var out *workspace.Schedule
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		out, err = readSchedule(ctx, tx, workspaceID, subject, id)
		return err
	})
	return out, err
}

// ScheduleChange is what a member changes; nil stays as it is.
type ScheduleChange struct {
	Name   *string
	Input  json.RawMessage
	Rule   *workspace.ScheduleRule
	Status string // "" | active | paused
}

// lockSchedule takes the member's row and then the schedule.
func (s *Store) lockSchedule(ctx context.Context, tx pgx.Tx, tenant, workspaceID, subject, id string) (*GrantRow, *scheduleRow, error) {
	if !IsUUID(id) {
		return nil, nil, fail("NOT_FOUND", "schedule not found")
	}
	g, err := s.lockMember(ctx, tx, tenant, subject)
	if err != nil {
		return nil, nil, err
	}
	sc, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM schedules s WHERE id = $1 AND workspace_id = $2 AND subject = $3 FOR UPDATE`, id, workspaceID, subject))
	return g, sc, err
}

// ChangeSchedule changes one of the member's schedules. The next time is counted from now when the times change or the schedule is resumed.
func (s *Store) ChangeSchedule(ctx context.Context, tenant, workspaceID, subject, id string, ch ScheduleChange, limits ScheduleLimits, ifMatch int) (*workspace.Schedule, error) {
	var out *workspace.Schedule
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		g, sc, err := s.lockSchedule(ctx, tx, tenant, workspaceID, subject, id)
		if err != nil {
			return err
		}
		if ifMatch != 0 && ifMatch != sc.Version {
			return fail("CONFLICT", "the schedule is at version %d", sc.Version)
		}
		now := s.now()
		if ch.Name != nil {
			sc.Name = *ch.Name
		}
		if ch.Input != nil {
			sc.Input = ch.Input
		}
		if ch.Rule != nil {
			sc.Rule = *ch.Rule
		}
		failures := sc.Failures
		switch {
		case ch.Status == workspace.ScheduleActive && sc.Status != workspace.ScheduleActive:
			if !slices.Contains(workspace.ScheduleResumedByGrant, sc.PausedCode) { // one that waits for a consent is counted already
				if err := s.roomForOne(ctx, tx, g, limits); err != nil {
					return err
				}
			} else if g.Held {
				return fail("SCHEDULES_HELD", "an administrator has stopped your scheduled tasks")
			}
			failures = 0
			if g.State == workspace.GrantActive {
				sc.Status, sc.PausedCode = workspace.ScheduleActive, ""
			} else if sc.PausedCode == "" || !slices.Contains(workspace.ScheduleResumedByGrant, sc.PausedCode) {
				sc.PausedCode = workspace.PausedNoGrant
			}
		case ch.Status == workspace.SchedulePaused:
			sc.Status, sc.PausedCode = workspace.SchedulePaused, ""
		}
		var next, code any
		if sc.Status == workspace.ScheduleActive {
			at := sc.Rule.Next(now)
			if ch.Rule == nil && ch.Status == "" && sc.NextDue != nil {
				at = *sc.NextDue
			}
			next = at
		}
		if sc.PausedCode != "" {
			code = sc.PausedCode
		}
		if _, err := tx.Exec(ctx, `UPDATE schedules SET spec = $2, status = $3, paused_code = $4, next_due = $5, failures = $6, version = version + 1, updated_at = $7 WHERE id = $1`,
			id, sc.spec(), sc.Status, code, next, failures, now); err != nil {
			return err
		}
		if err := Audit(ctx, tx, tenant, subject, "schedule.change", id, map[string]any{"name": ch.Name != nil, "input": ch.Input != nil, "rule": ch.Rule != nil, "status": sc.Status}); err != nil {
			return err
		}
		out, err = readSchedule(ctx, tx, workspaceID, subject, id)
		return err
	})
	return out, err
}

// DeleteSchedule deletes one of the member's schedules. Its firings stay; one that has not started is not started any more, one that has goes on.
func (s *Store) DeleteSchedule(ctx context.Context, tenant, workspaceID, subject, id string) error {
	return s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		_, sc, err := s.lockSchedule(ctx, tx, tenant, workspaceID, subject, id)
		if err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `UPDATE schedule_firings SET status = 'skipped', code = 'deleted', lease_token = NULL, lease_until = NULL, ended_at = $2, updated_at = $2 WHERE schedule_id = $1 AND status = 'due'`, id, now); err != nil {
			return err
		}
		if sc.Notice != "" {
			if err := closeNotices(ctx, tx, `external_ref = $1`, noticeRef(id, sc.Notice), "deleted", now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM schedules WHERE id = $1`, id); err != nil {
			return err
		}
		return Audit(ctx, tx, tenant, subject, "schedule.delete", id, nil)
	})
}

// RunSchedule makes a firing now, by the member's hand. The bounds are asked here so that the member hears of them at once; the start asks them again.
func (s *Store) RunSchedule(ctx context.Context, tenant, workspaceID, subject, id, idem, request string, limits ScheduleLimits) (out *workspace.ScheduleFiring, replayed bool, err error) {
	err = s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		g, sc, err := s.lockSchedule(ctx, tx, tenant, workspaceID, subject, id)
		if err != nil {
			return err
		}
		if idem != "" {
			prior, err := firingsOf(ctx, tx, `subject = $1 AND idem = $2`, subject, idem)
			if err != nil {
				return err
			}
			if len(prior) > 0 {
				if prior[0].request != request {
					return fail("CONFLICT", "the Idempotency-Key was used for a different request")
				}
				out, replayed = prior[0].view(), true
				return nil
			}
		}
		if g.Held {
			return fail("SCHEDULES_HELD", "an administrator has stopped your scheduled tasks")
		}
		if g.State != workspace.GrantActive {
			return fail("SCHEDULE_NO_GRANT", "there is no consent to run tasks while you are away")
		}
		if erased, err := s.erased(ctx, tx, tenant, subject); err != nil || erased {
			return cmpErr(err, fail("SUBJECT_ERASED", "an erasure of this subject was approved"))
		}
		if n, err := count(ctx, tx, `SELECT count(*) FROM schedule_firings WHERE schedule_id = $1 AND status IN ('due', 'starting', 'running')`, id); err != nil || n > 0 {
			return cmpErr(err, fail("SCHEDULE_RUNNING", "the schedule is running, or about to"))
		}
		now := s.now()
		if n, err := startedSince(ctx, tx, `AND subject = $2`, now, subject); err != nil || n >= limits.StartsPerDay {
			return cmpErr(err, fail("SCHEDULE_LIMIT", "your scheduled runs of the last 24 hours are used up (%d)", n))
		}
		f, err := insertFiring(ctx, tx, sc, now, workspace.FiringByHand, workspace.FiringDue, "", idem, request, now)
		if err != nil {
			return err
		}
		if f == nil { // the one of this very moment has ended already
			return fail("SCHEDULE_RUNNING", "the schedule has just run")
		}
		out = f.view()
		return Audit(ctx, tx, tenant, subject, "schedule.run", id, map[string]any{"firing": f.ID})
	})
	return out, replayed, err
}

// startedSince counts the firings that count for the day: those that were started within 24 hours, and those that are being started.
func startedSince(ctx context.Context, tx pgx.Tx, where string, now time.Time, args ...any) (int, error) {
	return count(ctx, tx, `SELECT count(*) FROM schedule_firings WHERE (started_at > $1 OR status = 'starting') `+where, append([]any{now.Add(-scheduleDay)}, args...)...)
}

// ListFirings lists the last firings of one of the member's schedules, the latest first.
func (s *Store) ListFirings(ctx context.Context, tenant, workspaceID, subject, id string, limit int) ([]workspace.ScheduleFiring, error) {
	if _, err := s.GetSchedule(ctx, tenant, workspaceID, subject, id); err != nil {
		return nil, err
	}
	out := []workspace.ScheduleFiring{}
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		all, err := firingsOf(ctx, tx, `schedule_id = $1 AND subject = $2 ORDER BY due_at DESC LIMIT $3`, id, subject, limit)
		for _, f := range all {
			out = append(out, *f.view())
		}
		return err
	})
	return out, err
}

// ScheduleAdminView is what an administrator reads: who, the states, the times and the counts. Neither names nor what is to be done.
func (s *Store) ScheduleAdminView(ctx context.Context, tenant string) (*workspace.ScheduleAdminView, error) {
	out := &workspace.ScheduleAdminView{Members: []workspace.ScheduleMember{}, Schedules: []workspace.ScheduleOverview{}}
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		since := s.now().Add(-scheduleDay)
		rows, err := tx.Query(ctx, `SELECT m.subject, m.state, m.held, (SELECT count(*)::int FROM schedules s WHERE s.subject = m.subject AND s.status = 'active'),
				(SELECT count(*)::int FROM schedule_firings f WHERE f.subject = m.subject AND f.started_at > $1) FROM schedule_members m ORDER BY m.subject LIMIT 1000`, since)
		if err != nil {
			return err
		}
		members, err := pgx.CollectRows(rows, pgx.RowToStructByPos[workspace.ScheduleMember])
		if err != nil {
			return err
		}
		out.Members = append(out.Members, members...)
		rows, err = tx.Query(ctx, `SELECT s.id::text, s.workspace_id::text, s.subject, s.app, s.action, s.status, coalesce(s.paused_code, ''), s.next_due, l.due_at, coalesce(l.status, ''), s.failures,
				(SELECT count(*)::int FROM schedule_firings f WHERE f.schedule_id = s.id AND f.started_at > $1), s.created_at
			FROM schedules s LEFT JOIN LATERAL (SELECT due_at, status FROM schedule_firings f WHERE f.schedule_id = s.id ORDER BY due_at DESC LIMIT 1) l ON true
			ORDER BY s.subject, s.created_at, s.id LIMIT 1000`, since)
		if err != nil {
			return err
		}
		all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[workspace.ScheduleOverview])
		out.Schedules = append(out.Schedules, all...)
		return err
	})
	return out, err
}

// HoldSchedules stops everything a member has scheduled, or lets it go on: by the member and not by the schedule, which could be deleted and made again.
func (s *Store) HoldSchedules(ctx context.Context, tenant, subject string, held bool, by string) (*workspace.ScheduleMember, error) {
	if subject == "" || len(subject) > 1024 || !workspace.Storable(subject) {
		return nil, fail("INVALID", "subject is required (at most 256 characters)")
	}
	out := &workspace.ScheduleMember{}
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		if len([]rune(subject)) > 256 {
			return fail("INVALID", "subject is required (at most 256 characters)")
		}
		g, err := s.lockMember(ctx, tx, tenant, subject)
		if err != nil {
			return err
		}
		if g.Held != held {
			if _, err := tx.Exec(ctx, `UPDATE schedule_members SET held = $2, updated_at = $3 WHERE subject = $1`, subject, held, s.now()); err != nil {
				return err
			}
			if err := Audit(ctx, tx, tenant, by, "schedule.hold", "", map[string]any{"subject": subject, "held": held}); err != nil {
				return err
			}
		}
		out.Subject, out.Grant, out.Held = subject, g.State, held
		if out.Active, err = count(ctx, tx, `SELECT count(*) FROM schedules WHERE subject = $1 AND status = 'active'`, subject); err != nil {
			return err
		}
		out.Started, err = count(ctx, tx, `SELECT count(*) FROM schedule_firings WHERE subject = $1 AND started_at > $2`, subject, s.now().Add(-scheduleDay))
		return err
	})
	return out, err
}

// ---- firings ----

// FiringCall is what a firing starts, written before the first request to idp-host: a retry records what was sent, whatever has changed since.
type FiringCall struct {
	Name        string           `json:"name"`
	TZ          string           `json:"tz"`
	App         string           `json:"app"`
	AppVersion  string           `json:"appVersion,omitempty"`
	Action      string           `json:"action"`
	Target      workspace.Target `json:"target,omitzero"`
	InputDigest string           `json:"inputDigest,omitempty"`
}

// Firing is one firing as a worker has it.
type Firing struct {
	ID, Tenant, WorkspaceID, Subject, ScheduleID string
	DueAt                                        time.Time
	Origin, Status, Code                         string
	Call                                         FiringCall
	RunID, ThreadID                              string
	LastEvent                                    int64
	Lease                                        string // the mark this worker holds it under
	Attempts                                     int
	NotBefore                                    time.Time
	StartedAt, EndedAt                           *time.Time
	request                                      string
}

// Title is what the inbox calls the firing.
func (f *Firing) Title() string { return workspace.ScheduleTitle(f.Call.Name, f.Call.TZ, f.DueAt) }

func (f *Firing) view() *workspace.ScheduleFiring {
	v := &workspace.ScheduleFiring{ID: f.ID, ScheduleID: f.ScheduleID, DueAt: f.DueAt, Origin: f.Origin, Status: f.Status, Code: f.Code, StartedAt: f.StartedAt, EndedAt: f.EndedAt}
	if f.StartedAt != nil {
		v.RunID, v.ThreadID = f.RunID, f.ThreadID
	}
	return v
}

const firingCols = `id::text, tenant_id::text, workspace_id::text, subject, schedule_id::text, due_at, origin, status, coalesce(code, ''), call, run_id, thread_id, last_event, coalesce(lease_token::text, ''), attempts, not_before, started_at, ended_at, coalesce(request, '')`

func scanFiring(row pgx.Row) (*Firing, error) {
	var f Firing
	var call []byte
	if err := row.Scan(&f.ID, &f.Tenant, &f.WorkspaceID, &f.Subject, &f.ScheduleID, &f.DueAt, &f.Origin, &f.Status, &f.Code, &call, &f.RunID, &f.ThreadID, &f.LastEvent, &f.Lease, &f.Attempts, &f.NotBefore, &f.StartedAt, &f.EndedAt, &f.request); err != nil {
		return nil, err
	}
	return &f, json.Unmarshal(call, &f.Call)
}

func firingsOf(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]*Firing, error) {
	rows, err := tx.Query(ctx, `SELECT `+firingCols+` FROM schedule_firings WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Firing, error) { return scanFiring(row) })
}

// insertFiring writes a firing of a schedule; nil when the schedule has one at that moment.
func insertFiring(ctx context.Context, tx pgx.Tx, sc *scheduleRow, due time.Time, origin, status, code, idem, request string, now time.Time) (*Firing, error) {
	id := NewUUID()
	plain := strings.ReplaceAll(id, "-", "")
	call, _ := json.Marshal(FiringCall{Name: sc.Name, TZ: sc.Rule.TZ, App: sc.App, Action: sc.Action})
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	var ended any
	if status == workspace.FiringSkipped {
		ended = now
	}
	f, err := scanFiring(tx.QueryRow(ctx, `INSERT INTO schedule_firings (id, tenant_id, workspace_id, subject, schedule_id, due_at, origin, status, code, call, run_id, thread_id, not_before, ended_at, idem, request, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $13, $13) ON CONFLICT (schedule_id, due_at) DO NOTHING RETURNING `+firingCols,
		id, sc.Tenant, sc.WorkspaceID, sc.Subject, sc.ID, due, origin, status, null(code), call, "ws_"+plain, "sch_"+plain, now, ended, null(idem), null(request)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return f, err
}

// RegisterFirings writes a firing for every schedule that is due and counts its next time from now, in one transaction. Whatever number of times has
// passed, only the latest is written; one that is later than late is written as missed. The schedules of a member who is held only have their next time
// counted. It returns the ones that were missed.
func (s *Store) RegisterFirings(ctx context.Context, tenant string, limit int, late time.Duration) (missed []*Firing, more bool, err error) {
	err = s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		now := s.now()
		due, err := schedulesOf(ctx, tx, `status = 'active' AND next_due <= $1 ORDER BY next_due LIMIT $2 FOR UPDATE SKIP LOCKED`, now, limit)
		if err != nil {
			return err
		}
		more = len(due) == limit
		for _, sc := range due {
			at := *sc.NextDue
			next := sc.Rule.Next(at)
			for !next.IsZero() && !next.After(now) {
				at, next = next, sc.Rule.Next(next)
			}
			if next.IsZero() {
				if _, err := tx.Exec(ctx, `UPDATE schedules SET status = 'paused', paused_code = 'invalid_input', next_due = NULL, version = version + 1, updated_at = $2 WHERE id = $1`, sc.ID, now); err != nil {
					return err
				}
				continue
			}
			var held bool
			if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT held FROM schedule_members WHERE subject = $1), false)`, sc.Subject).Scan(&held); err != nil {
				return err
			}
			if !held {
				status, code := workspace.FiringDue, ""
				if now.Sub(at) > late {
					status, code = workspace.FiringSkipped, workspace.FiringMissed
				}
				f, err := insertFiring(ctx, tx, sc, at, workspace.FiringByTime, status, code, "", "", now)
				if err != nil {
					return err
				}
				if f != nil && code != "" {
					missed = append(missed, f)
					if err := notRun(ctx, tx, sc, f, workspace.ScheduleSentence(code), " — not run"); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE schedules SET next_due = $2 WHERE id = $1`, sc.ID, next); err != nil {
				return err
			}
		}
		return nil
	})
	return missed, more, err
}

func noticeRef(schedule, firing string) string { return "schedule:" + schedule + ":" + firing }

// notRun tells the member of a firing that brought nothing, or of a schedule that is paused. The firings of one streak share one item, named after the
// first of them; a success closes it, and what fails after that is a new one.
func notRun(ctx context.Context, tx pgx.Tx, sc *scheduleRow, f *Firing, sentence, suffix string) error {
	if sc.Notice == "" {
		sc.Notice = f.ID
		if _, err := tx.Exec(ctx, `UPDATE schedules SET notice = $2 WHERE id = $1`, sc.ID, f.ID); err != nil {
			return err
		}
	}
	if sentence == "" {
		return nil
	}
	return putNotice(ctx, tx, sc.Tenant, sc.WorkspaceID, sc.Subject, noticeRef(sc.ID, sc.Notice), workspace.Ref{System: "app:" + sc.App, Kind: "schedule", ID: sc.ID}, f.Title()+suffix, sentence)
}

// ErrLeaseLost says that another worker has the firing, or that it has ended: this one writes nothing more about it.
var ErrLeaseLost = errors.New("the firing is not this worker's any more")

// FiringLease is a firing under the mark of the worker that has it.
type FiringLease struct{ ID, Mark string }

// hold locks the firing for the transaction, when it is still under the mark.
func (l *FiringLease) hold(ctx context.Context, tx pgx.Tx) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM schedule_firings WHERE id = $1 AND lease_token = $2 FOR UPDATE`, l.ID, l.Mark).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	return err
}

// LeaseOf is the firing's lease.
func (f *Firing) LeaseOf() *FiringLease { return &FiringLease{ID: f.ID, Mark: f.Lease} }

// ClaimFirings takes firings that nobody has, each under a new random mark, for hold.
func (s *Store) ClaimFirings(ctx context.Context, tenant string, limit int, hold time.Duration) ([]*Firing, error) {
	var out []*Firing
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		now := s.now()
		rows, err := tx.Query(ctx, `UPDATE schedule_firings SET lease_token = gen_random_uuid(), lease_until = $2, updated_at = $1 WHERE id IN (SELECT id FROM schedule_firings
			WHERE status IN ('due', 'starting', 'running') AND not_before <= $1 AND (lease_until IS NULL OR lease_until <= $1) ORDER BY not_before, due_at, id LIMIT $3 FOR UPDATE SKIP LOCKED)
			RETURNING `+firingCols, now, now.Add(hold), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Firing, error) { return scanFiring(row) })
		return err
	})
	return out, err
}

// under runs one statement about a firing under its mark; the first two parameters are the firing and the mark.
func (s *Store) under(ctx context.Context, f *Firing, q string, args ...any) error {
	return s.InTenant(ctx, f.Tenant, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, q, append([]any{f.ID, f.Lease}, args...)...)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}
		return err
	})
}

// KeepFiring lengthens the lease and writes how far the run's stream was followed.
func (s *Store) KeepFiring(ctx context.Context, f *Firing, hold time.Duration, lastEvent int64) error {
	now := s.now()
	return s.under(ctx, f, `UPDATE schedule_firings SET lease_until = $3, last_event = greatest(last_event, $4), updated_at = $5 WHERE id = $1 AND lease_token = $2`, now.Add(hold), lastEvent, now)
}

// PutBack gives a firing up until a later time. back says that idp-host has certainly not made its run: it is due again and holds no place.
func (s *Store) PutBack(ctx context.Context, f *Firing, notBefore time.Time, back bool) error {
	return s.under(ctx, f, `UPDATE schedule_firings SET lease_token = NULL, lease_until = NULL, not_before = $3, status = CASE WHEN $4 AND status = 'starting' THEN 'due' ELSE status END, updated_at = $5
		WHERE id = $1 AND lease_token = $2`, notBefore, back, s.now())
}

// FiringNow reads a firing as it is, for a worker that lost it.
func (s *Store) FiringNow(ctx context.Context, tenant, id string) (*Firing, error) {
	var out *Firing
	err := s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		out, err = scanFiring(tx.QueryRow(ctx, `SELECT `+firingCols+` FROM schedule_firings WHERE id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return fail("NOT_FOUND", "firing not found")
		}
		return err
	})
	return out, err
}

// ScheduleOf reads the schedule of a firing for the worker; NOT_FOUND when it was deleted.
func (s *Store) ScheduleOf(ctx context.Context, f *Firing) (*workspace.Schedule, error) {
	var out *workspace.Schedule
	err := s.InTenant(ctx, f.Tenant, func(tx pgx.Tx) error {
		r, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM schedules s WHERE id = $1`, f.ScheduleID))
		if err == nil {
			out = &r.Schedule
		}
		return err
	})
	return out, err
}

// What ReserveFiring says besides a code to skip the firing with.
const (
	Reserved = ""     // the firing has its place: it may be sent
	NoPlace  = "full" // the runs that go on are as many as there may be: it waits
)

func lockScheduleTenant(ctx context.Context, tx pgx.Tx, tenant string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "ws-schedules:"+tenant)
	return err
}

// ReserveFiring asks everything the database knows about whether a firing may start, and takes its place: under the tenant's lock and the member's row,
// so that two workers cannot both take the last one. call is what will be sent. A firing that has its place already keeps it, whatever the counts are now:
// idp-host may have its run.
func (s *Store) ReserveFiring(ctx context.Context, f *Firing, call FiringCall, limits ScheduleLimits) (verdict string, err error) {
	raw, _ := json.Marshal(call)
	err = s.InTenant(ctx, f.Tenant, func(tx pgx.Tx) error {
		if err := lockScheduleTenant(ctx, tx, f.Tenant); err != nil {
			return err
		}
		g, err := s.lockMember(ctx, tx, f.Tenant, f.Subject)
		if err != nil {
			return err
		}
		sc, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM schedules s WHERE id = $1 FOR UPDATE`, f.ScheduleID))
		if err != nil && !isNotFound(err) {
			return err
		}
		if err := f.LeaseOf().hold(ctx, tx); err != nil {
			return err
		}
		if verdict, err = s.mayStart(ctx, tx, f, g, sc, limits); err != nil || verdict != Reserved {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE schedule_firings SET status = 'starting', attempts = attempts + 1, call = $2, updated_at = $3 WHERE id = $1`, f.ID, raw, s.now())
		if err == nil {
			f.Status, f.Call, f.Attempts = workspace.FiringStarting, call, f.Attempts+1
		}
		return err
	})
	return verdict, err
}

func (s *Store) mayStart(ctx context.Context, tx pgx.Tx, f *Firing, g *GrantRow, sc *scheduleRow, limits ScheduleLimits) (string, error) {
	switch {
	case g.Held:
		return workspace.FiringHeld, nil
	case g.State == workspace.GrantRefused:
		return workspace.PausedGrantRefused, nil
	case g.State != workspace.GrantActive:
		return workspace.PausedNoGrant, nil
	case sc == nil:
		return workspace.FiringDeleted, nil
	case f.Status == workspace.FiringStarting:
		return Reserved, nil
	case sc.Status == workspace.SchedulePaused && f.Origin == workspace.FiringByTime:
		return workspace.FiringPaused, nil
	}
	now := s.now()
	for _, c := range []struct {
		verdict string
		limit   int
		where   string
		args    []any
	}{
		{workspace.FiringStillRunning, 1, `status IN ('starting', 'running') AND schedule_id = $1`, []any{f.ScheduleID}},
		{workspace.FiringLimit, limits.StartsPerDay, `(started_at > $2 OR status = 'starting') AND subject = $1`, []any{f.Subject, now.Add(-scheduleDay)}},
		{workspace.FiringLimit, limits.StartsPerTenantDay, `(started_at > $1 OR status = 'starting')`, []any{now.Add(-scheduleDay)}},
		{NoPlace, limits.ActivePerMember, `status IN ('starting', 'running') AND subject = $1`, []any{f.Subject}},
		{NoPlace, limits.ActivePerTenant, `status IN ('starting', 'running')`, nil},
	} {
		n, err := count(ctx, tx, `SELECT count(*) FROM schedule_firings WHERE `+c.where, c.args...)
		if err != nil {
			return "", err
		}
		if n >= c.limit {
			return c.verdict, nil
		}
	}
	return Reserved, nil
}

// PlaceFor says what ReserveFiring would say now, without taking the place: a firing that has to wait then does not trouble the identity provider.
func (s *Store) PlaceFor(ctx context.Context, f *Firing, limits ScheduleLimits) (verdict string, err error) {
	err = s.InTenant(ctx, f.Tenant, func(tx pgx.Tx) error {
		g, err := scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM schedule_members WHERE subject = $1`, f.Subject), f.Tenant)
		if errors.Is(err, pgx.ErrNoRows) {
			g, err = &GrantRow{State: workspace.GrantNone}, nil
		}
		if err != nil {
			return err
		}
		sc, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM schedules s WHERE id = $1`, f.ScheduleID))
		if err != nil && !isNotFound(err) {
			return err
		}
		verdict, err = s.mayStart(ctx, tx, f, g, sc, limits)
		return err
	})
	return verdict, err
}

// StartedFiring writes that idp-host has the run: the invocation, without which the member could neither open the conversation nor confirm anything in it,
// and the firing's state, both or neither. A run that was erased in the meantime is GONE, and a firing that is somebody else's is ErrLeaseLost.
func (s *Store) StartedFiring(ctx context.Context, f *Firing, v workspace.Invocation) error {
	return s.InTenant(ctx, f.Tenant, func(tx pgx.Tx) error {
		if err := f.LeaseOf().hold(ctx, tx); err != nil {
			return err
		}
		if err := lockThread(ctx, tx, f.Tenant, f.ThreadID); err != nil {
			return err
		}
		if err := lockRun(ctx, tx, f.Tenant, f.RunID); err != nil {
			return err
		}
		if n, err := count(ctx, tx, `SELECT count(*) FROM run_tombstones WHERE run = $1`, f.RunID); err != nil || n > 0 {
			return cmpErr(err, fail("GONE", "the run was deleted"))
		}
		if _, _, err := recordInvocation(ctx, tx, f.Tenant, v, "schedule:"+f.ID, hexSHA([]byte(f.ID))); err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `UPDATE schedule_firings SET status = 'running', started_at = $2, updated_at = $2 WHERE id = $1`, f.ID, now); err != nil {
			return err
		}
		f.Status, f.StartedAt = workspace.FiringRunning, &now
		return nil
	})
}

// FiringEnd is how a firing ends.
type FiringEnd struct {
	Status string // done | skipped | failed
	Code   string
	// Counts: a failure of the run itself, one of the three in a row that pause the schedule. A failure of the platform is none.
	Counts bool
	// Pause is the code the schedule is paused with; "" does not pause it.
	Pause string
	// Quiet: the member is not told; something else has told them, or they did it.
	Quiet bool
}

// EndFiring writes the end of a firing under its mark, and what follows from it for the schedule and for the inbox, in one transaction.
func (s *Store) EndFiring(ctx context.Context, f *Firing, end FiringEnd) error {
	return s.InTenant(ctx, f.Tenant, func(tx pgx.Tx) error {
		sc, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM schedules s WHERE id = $1 FOR UPDATE`, f.ScheduleID))
		if err != nil && !isNotFound(err) {
			return err
		}
		if err := f.LeaseOf().hold(ctx, tx); err != nil {
			return err
		}
		now := s.now()
		var code any
		if end.Code != "" {
			code = end.Code
		}
		if _, err := tx.Exec(ctx, `UPDATE schedule_firings SET status = $2, code = $3, lease_token = NULL, lease_until = NULL, ended_at = $4, updated_at = $4 WHERE id = $1`, f.ID, end.Status, code, now); err != nil {
			return err
		}
		f.Status, f.Code = end.Status, end.Code
		if sc == nil {
			return nil
		}
		if f.StartedAt != nil { // a result is there: the older ones that the member has read go
			if err := closeRead(ctx, tx, f, now); err != nil {
				return err
			}
		}
		if end.Status == workspace.FiringDone && end.Code == "" {
			if sc.Notice != "" {
				if err := closeNotices(ctx, tx, `external_ref = $1`, noticeRef(sc.ID, sc.Notice), "succeeded", now); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `UPDATE schedules SET failures = 0, notice = NULL WHERE id = $1`, sc.ID)
			return err
		}
		if end.Counts {
			sc.Failures++
			if _, err := tx.Exec(ctx, `UPDATE schedules SET failures = $2 WHERE id = $1`, sc.ID, sc.Failures); err != nil {
				return err
			}
			if sc.Failures >= maxPausedFailures && end.Pause == "" {
				end.Pause = workspace.PausedFailures
			}
		}
		sentence, suffix := workspace.ScheduleSentence(end.Code), " — not run"
		if end.Quiet || f.StartedAt != nil { // a run that was started has an item of its own, which says how it ended
			sentence = ""
		}
		if end.Pause != "" && sc.Status == workspace.ScheduleActive {
			if _, err := tx.Exec(ctx, `UPDATE schedules SET status = 'paused', paused_code = $2, next_due = NULL, version = version + 1, updated_at = $3 WHERE id = $1`, sc.ID, end.Pause, now); err != nil {
				return err
			}
			if !end.Quiet {
				sentence, suffix = workspace.ScheduleSentence(end.Pause), " — paused"
			}
			if err := Audit(ctx, tx, f.Tenant, RunProducer, "schedule.pause", sc.ID, map[string]any{"code": end.Pause}); err != nil {
				return err
			}
		}
		if end.Status == workspace.FiringDone { // cancelled by the member: neither a success nor a failure
			return nil
		}
		return notRun(ctx, tx, sc, f, sentence, suffix)
	})
}

// closeRead resolves the items of the schedule's earlier runs that have ended and whose result the member has read: read after its last change, not only
// opened while the run went on.
func closeRead(ctx context.Context, tx pgx.Tx, f *Firing, now time.Time) error {
	res, _ := json.Marshal(workspace.Resolution{Outcome: "superseded", By: RunProducer, At: now.UTC()})
	_, err := tx.Exec(ctx, `UPDATE inbox_items i SET status = 'resolved', resolution = $4, version = version + 1, updated_at = now()
		WHERE i.producer = '`+RunProducer+`' AND i.status = 'open' AND i.external_ref IN (SELECT 'run:' || run_id FROM schedule_firings WHERE schedule_id = $1 AND id <> $2 AND started_at IS NOT NULL AND ended_at IS NOT NULL)
			AND EXISTS (SELECT 1 FROM inbox_marks m WHERE m.item_id = i.id AND m.subject = $3 AND m.read_at >= i.updated_at)`, f.ScheduleID, f.ID, f.Subject, res)
	return err
}

// PurgeSchedules deletes the firings that ended before a moment and the consents nobody finished.
func (s *Store) PurgeSchedules(ctx context.Context, tenant string, before time.Time) error {
	return s.InTenant(ctx, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM schedule_firings WHERE ended_at < $1`, before); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM schedule_grant_pending WHERE expires_at <= $1`, s.now())
		return err
	})
}

// Tenants lists the tenants: the background work visits each, bound to it.
func (s *Store) Tenants(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text FROM tenants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ScheduleStats is what /metrics says of the schedules of every tenant.
type ScheduleStats struct {
	Lag    time.Duration  // how long the firing that waits longest has been due without having been started
	Grants map[string]int // members by the state of their grant
}

// ScheduleStats reads them.
func (s *Store) ScheduleStats(ctx context.Context) (ScheduleStats, error) {
	out := ScheduleStats{Grants: map[string]int{}}
	tenants, err := s.Tenants(ctx)
	if err != nil {
		return out, err
	}
	for _, t := range tenants {
		err := s.InTenant(ctx, t, func(tx pgx.Tx) error {
			var oldest *time.Time
			if err := tx.QueryRow(ctx, `SELECT least((SELECT min(due_at) FROM schedule_firings WHERE status IN ('due', 'starting')),
				(SELECT min(next_due) FROM schedules s WHERE status = 'active' AND NOT EXISTS (SELECT 1 FROM schedule_members m WHERE m.subject = s.subject AND m.held)))`).Scan(&oldest); err != nil {
				return err
			}
			if oldest != nil {
				out.Lag = max(out.Lag, s.now().Sub(*oldest))
			}
			rows, err := tx.Query(ctx, `SELECT state, count(*)::int FROM schedule_members GROUP BY state`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var state string
				var n int
				if err := rows.Scan(&state, &n); err != nil {
					return err
				}
				out.Grants[state] += n
			}
			return rows.Err()
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
