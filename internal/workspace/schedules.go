package workspace

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Agents that start on their own (ADR-0001 D129 to D132; contract idp.telos.workspace 1.11.0). A schedule is a member's: an action of an app, what to
// put into it and when. It runs as the member, with an offline grant they gave at the identity provider, and it starts a new conversation every time.

// The states of a schedule.
const (
	ScheduleActive = "active"
	SchedulePaused = "paused"
)

// Why a schedule is paused; none when the member paused it. Those of the grant end with the next consent (ScheduleResumedByGrant), the others when the
// member resumes it.
const (
	PausedNoGrant        = "no_grant"        // it was made without a grant, or the member stopped it
	PausedGrantRefused   = "grant_refused"   // the identity provider takes the grant no more
	PausedGrantExpired   = "grant_expired"   // the grant came to its own end
	PausedNotMember      = "not_member"      // the member is not in the workspace any more
	PausedForbidden      = "forbidden"       // the member has not the role the action or this service asks for
	PausedAppGone        = "app_gone"        // the app is not installed
	PausedAppRevoked     = "app_revoked"     // its release was revoked
	PausedNotSchedulable = "not_schedulable" // the release has not the action, or it may not run on its own any more
	PausedInvalidInput   = "invalid_input"   // the action of the present release does not take the input
	PausedFailures       = "failures"        // three runs in a row failed
	PausedErased         = "erased"
)

// ScheduleResumedByGrant are the codes of the schedules that a new consent resumes.
var ScheduleResumedByGrant = []string{PausedNoGrant, PausedGrantRefused, PausedGrantExpired}

// SchedulePausedCodes is the closed set the contract lists.
var SchedulePausedCodes = []string{PausedNoGrant, PausedGrantRefused, PausedGrantExpired, PausedNotMember, PausedForbidden, PausedAppGone, PausedAppRevoked, PausedNotSchedulable, PausedInvalidInput, PausedFailures, PausedErased}

// The states of a firing: due and starting come before the run, running while it goes on (a run that waits for the member's confirmation goes on), and
// one of the other three at the end.
const (
	FiringDue      = "due"
	FiringStarting = "starting"
	FiringRunning  = "running"
	FiringDone     = "done"
	FiringSkipped  = "skipped" // no run was started
	FiringFailed   = "failed"
)

// Where a firing came from.
const (
	FiringByTime = "time"
	FiringByHand = "manual"
)

// Why a firing ended as it did, besides the codes a schedule is paused with.
const (
	FiringMissed       = "missed"        // skipped: the service was not there when it was due, and for more than an hour after
	FiringStillRunning = "still_running" // skipped: the one before had not ended
	FiringLimit        = "limit"         // skipped: the member's or the organization's runs of the day are used up
	FiringBusy         = "busy"          // skipped: there was no place for it within an hour
	FiringHeld         = "held"          // skipped: an administrator holds the member's schedules
	FiringPaused       = "paused"        // skipped: the schedule was paused before it started
	FiringDeleted      = "deleted"       // skipped: the schedule was deleted before it started; done: the conversation was
	FiringUnavailable  = "unavailable"   // failed: idp-host or the identity provider was not there for an hour
	FiringRefused      = "refused"       // failed: idp-host did not take the run
	FiringRunFailed    = "run_failed"    // failed: the run ended with an error
	FiringLost         = "lost"          // failed: how the run ended could not be learned
	FiringCancelled    = "cancelled"     // done: the member cancelled the run
)

// FiringCodes is the closed set the contract lists.
var FiringCodes = append([]string{FiringMissed, FiringStillRunning, FiringLimit, FiringBusy, FiringHeld, FiringPaused, FiringDeleted, FiringUnavailable, FiringRefused, FiringRunFailed, FiringLost, FiringCancelled},
	SchedulePausedCodes...)

// MaxScheduleName is how many characters the name of a schedule has at most.
const MaxScheduleName = 80

// ValidScheduleName says whether a schedule can be called so.
func ValidScheduleName(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= MaxScheduleName && Storable(s)
}

// Schedule is what a member asked for, as the member reads it.
type Schedule struct {
	ID          string          `json:"scheduleId"`
	WorkspaceID string          `json:"workspaceId"`
	App         string          `json:"app"`
	Action      string          `json:"action"`
	Name        string          `json:"name"`
	Input       json.RawMessage `json:"input"`
	Rule        ScheduleRule    `json:"rule"`
	Status      string          `json:"status"`
	// PausedCode is one of SchedulePausedCodes; absent when the schedule is active or the member paused it.
	PausedCode string     `json:"pausedCode,omitempty"`
	NextDue    *time.Time `json:"nextDue,omitempty"`
	// Failures is how many runs in a row have failed; the third pauses the schedule.
	Failures  int       `json:"failures"`
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// Last is the latest firing.
	Last *ScheduleFiring `json:"last,omitempty"`
}

// ScheduleFiring is one time a schedule was due or was run by hand.
type ScheduleFiring struct {
	ID         string    `json:"firingId"`
	ScheduleID string    `json:"scheduleId"`
	DueAt      time.Time `json:"dueAt"`
	Origin     string    `json:"origin"`
	Status     string    `json:"status"`
	// Code is one of FiringCodes, for a firing that did not simply succeed.
	Code string `json:"code,omitempty"`
	// RunID and ThreadID are there once the run was started: the conversation the member can open.
	RunID     string     `json:"runId,omitempty"`
	ThreadID  string     `json:"threadId,omitempty"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// ScheduleList is the answer of GET /v1/workspaces/{ws}/schedules.
type ScheduleList struct {
	Schedules []Schedule `json:"schedules"`
}

// ScheduleFirings is the answer of GET /v1/workspaces/{ws}/schedules/{id}/firings, the latest first.
type ScheduleFirings struct {
	Firings []ScheduleFiring `json:"firings"`
}

// The states of a member's grant.
const (
	GrantNone     = "none"
	GrantActive   = "active"
	GrantRefused  = "refused"
	GrantRevoking = "revoking" // it is used no more, and the identity provider has not taken it back yet
)

// GrantStates is the closed set of them.
var GrantStates = []string{GrantNone, GrantActive, GrantRefused, GrantRevoking}

// ScheduleGrant is what a member reads of the grant their schedules run with. The grant itself is never shown to anybody.
type ScheduleGrant struct {
	State     string     `json:"state"`
	GrantedAt *time.Time `json:"grantedAt,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// Held: an administrator holds the member's schedules; nothing of theirs is started until an administrator lets them go on.
	Held bool `json:"held"`
}

// ScheduleGrantStart is where the member's browser goes to consent.
type ScheduleGrantStart struct {
	URL string `json:"url"`
}

// ScheduleOverview is what an administrator reads of a schedule: whose it is, its state, its times and its counts. Neither its name nor what it does.
type ScheduleOverview struct {
	ID          string     `json:"scheduleId"`
	WorkspaceID string     `json:"workspaceId"`
	Subject     string     `json:"subject"`
	App         string     `json:"app"`
	Action      string     `json:"action"`
	Status      string     `json:"status"`
	PausedCode  string     `json:"pausedCode,omitempty"`
	NextDue     *time.Time `json:"nextDue,omitempty"`
	LastDue     *time.Time `json:"lastDue,omitempty"`
	LastStatus  string     `json:"lastStatus,omitempty"`
	Failures    int        `json:"failures"`
	// Started is how many runs of it were started in the last 24 hours.
	Started   int       `json:"started"`
	CreatedAt time.Time `json:"createdAt"`
}

// ScheduleMember is what an administrator reads of a member who has used schedules.
type ScheduleMember struct {
	Subject string `json:"subject"`
	Grant   string `json:"grant"`
	Held    bool   `json:"held"`
	// Active and Started count the member's active schedules and the runs of the last 24 hours.
	Active  int `json:"active"`
	Started int `json:"started"`
}

// ScheduleAdminView is the answer of GET /v1/admin/schedules.
type ScheduleAdminView struct {
	Members   []ScheduleMember   `json:"members"`
	Schedules []ScheduleOverview `json:"schedules"`
}

// ScheduleTitle is what the inbox calls one firing: the schedule's name and when it was due, in the schedule's own time zone.
func ScheduleTitle(name, tz string, due time.Time) string {
	if loc, err := (ScheduleRule{TZ: tz}).zone(); err == nil {
		due = due.In(loc)
	}
	return fmt.Sprintf("%s · %d月%d日 %s", name, int(due.Month()), due.Day(), due.Format("15:04"))
}

// scheduleSentences say in the inbox why nothing ran or why nothing will. They name no address and nothing of the task.
var scheduleSentences = map[string]string{
	PausedGrantRefused:   "The consent to run tasks while you are away is not valid any more. Give it again to go on.",
	PausedGrantExpired:   "The consent to run tasks while you are away has ended. Give it again to go on.",
	PausedNoGrant:        "There is no consent to run tasks while you are away. Give it to go on.",
	PausedNotMember:      "The schedule is paused: you are not a member of this workspace any more.",
	PausedForbidden:      "The schedule is paused: you do not have the role this action needs.",
	PausedAppGone:        "The schedule is paused: the app is not installed in this workspace any more.",
	PausedAppRevoked:     "The schedule is paused: the app's release was revoked.",
	PausedNotSchedulable: "The schedule is paused: this action does not run on a schedule any more.",
	PausedInvalidInput:   "The schedule is paused: the action has changed and does not take what was set. Set it again.",
	PausedFailures:       "The schedule is paused: it failed three times in a row.",
	FiringMissed:         "It did not run: the service was not available at that time.",
	FiringStillRunning:   "It did not run: the run before it had not ended.",
	FiringLimit:          "It did not run: the scheduled runs of the last 24 hours are used up.",
	FiringBusy:           "It did not run: there was no free place within an hour.",
	FiringHeld:           "It did not run: an administrator has stopped your scheduled tasks.",
	FiringUnavailable:    "It did not run: the assistant service could not be reached within an hour.",
	FiringRefused:        "It did not run: the assistant service refused it.",
}

// ScheduleSentence is the fixed sentence of a code; "" when the code needs none.
func ScheduleSentence(code string) string { return scheduleSentences[code] }
