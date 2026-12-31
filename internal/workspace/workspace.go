// Package workspace holds the objects of the IDP Workspace (ADR-0001): workspaces and members, app
// manifests and releases (the app registry), installations, inbox items, work contexts, action
// invocations and the messages of the app bridge. The workspace owns these and nothing else: an
// inbox item points at an approval, run or task another system owns; an action is forwarded to the
// system that decides it.
package workspace

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Name is the shape of workspace, app and action names.
var Name = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)

// ActionName allows dots so actions group naturally (order.hold, approval.approve).
var ActionName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,62}[a-z0-9])?$`)

// Version is a semantic version.
var Version = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

// EntityType names a business object type (same shape as the CMI's).
var EntityType = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// Workspace is where a team works.
type Workspace struct {
	ID          string     `json:"workspaceId"`
	Name        string     `json:"name"`
	DisplayName string     `json:"displayName"`
	CreatedBy   string     `json:"createdBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	ArchivedAt  *time.Time `json:"archivedAt,omitempty"`
}

// Member is a subject in a workspace with workspace-local roles.
type Member struct {
	Subject string    `json:"subject"`
	Roles   []string  `json:"roles"`
	AddedBy string    `json:"addedBy"`
	AddedAt time.Time `json:"addedAt"`
}

// Entity is a business object reference.
type Entity struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Capabilities an app may request in its manifest; the shell grants nothing else over the bridge (D5).
const (
	CapContextRead   = "context.read"
	CapContextWrite  = "context.write"
	CapActionsInvoke = "actions.invoke"
	CapInboxRead     = "inbox.read"
	CapNotify        = "ui.notify"
	CapIdentityToken = "identity.token" // 1.1.0 (D15): short-lived tokens for the app's own backend
)

// Capabilities lists the known capabilities.
var Capabilities = []string{CapContextRead, CapContextWrite, CapActionsInvoke, CapInboxRead, CapNotify, CapIdentityToken}

// ManifestSchemaVersion is the manifest format this workspace reads.
const ManifestSchemaVersion = "idp.workspace.app/v1"

// Manifest describes an app (D2).
type Manifest struct {
	SchemaVersion string           `json:"schemaVersion"`
	Name          string           `json:"name"`
	Version       string           `json:"version"`
	Title         string           `json:"title"`
	Description   string           `json:"description,omitempty"`
	Publisher     string           `json:"publisher"`
	Entry         *Entry           `json:"entry,omitempty"` // the H5 page; absent = an app with actions only
	Capabilities  []string         `json:"capabilities"`
	Actions       []ActionContract `json:"actions"`
	Config        *ConfigSpec      `json:"config,omitempty"`
}

// Entry is where the app's page is served.
type Entry struct {
	URL string `json:"url"`
}

// Origin is the scheme://host[:port] of the entry (what the shell's frame and messages are bound to).
func (e Entry) Origin() string {
	u, err := url.Parse(e.URL)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ConfigSpec is the JSON Schema an installation's configuration must satisfy.
type ConfigSpec struct {
	Schema json.RawMessage `json:"schema"`
}

// ActionContract is something a member can do through an app: a validated input forwarded to the
// system that owns the decision (D4).
type ActionContract struct {
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	Input       json.RawMessage `json:"input"` // JSON Schema (an object schema)
	Target      Target          `json:"target"`
	Roles       []string        `json:"roles,omitempty"` // workspace-local roles allowed to invoke; empty = every member
	Confirm     bool            `json:"confirm,omitempty"`
	// Schedulable: a member may have it run at set times, without being there (D132). Only a host.run can be.
	Schedulable bool `json:"schedulable,omitempty"`
}

// Target kinds.
const (
	TargetHostRun     = "host.run"     // start an AgentRun of an agent on idp-host
	TargetEERDecision = "eer.decision" // decide an approval on idp-eer
	TargetWebhook     = "webhook"      // POST to the app's own backend
)

// Target is where an action is forwarded.
type Target struct {
	Kind string `json:"kind"`
	// host.run
	Agent string `json:"agent,omitempty"`
	// eer.decision
	Decision string `json:"decision,omitempty"` // approve | reject
	// webhook
	URL string `json:"url,omitempty"`
}

// Validate checks a manifest beyond its schema: names, versions, unique actions, known capabilities,
// HTTPS (or loopback HTTP) URLs, and that an action-invoking app asked for the capability.
func (m *Manifest) Validate() error {
	switch {
	case m.SchemaVersion != ManifestSchemaVersion:
		return fmt.Errorf("schemaVersion must be %s", ManifestSchemaVersion)
	case !Name.MatchString(m.Name):
		return fmt.Errorf("name %q is not a lowercase name", m.Name)
	case !Version.MatchString(m.Version):
		return fmt.Errorf("version %q is not a semantic version", m.Version)
	case len(m.Version) > 64:
		return fmt.Errorf("version is at most 64 characters")
	case strings.TrimSpace(m.Title) == "" || utf8.RuneCountInString(m.Title) > 200:
		return fmt.Errorf("title is required (at most 200 characters)")
	case strings.TrimSpace(m.Publisher) == "" || utf8.RuneCountInString(m.Publisher) > 200:
		return fmt.Errorf("publisher is required (at most 200 characters)")
	case utf8.RuneCountInString(m.Description) > 2000:
		return fmt.Errorf("description is at most 2000 characters")
	case len(m.Actions) > 50:
		return fmt.Errorf("at most 50 actions")
	}
	if m.Entry != nil {
		if err := checkURL(m.Entry.URL); err != nil {
			return fmt.Errorf("entry.url: %w", err)
		}
	}
	known := map[string]bool{}
	for _, c := range Capabilities {
		known[c] = true
	}
	seen := map[string]bool{}
	for _, c := range m.Capabilities {
		if !known[c] {
			return fmt.Errorf("unknown capability %q", c)
		}
		if seen[c] {
			return fmt.Errorf("capability %q listed twice", c)
		}
		seen[c] = true
	}
	if len(m.Capabilities) > 0 && m.Entry == nil {
		return fmt.Errorf("bridge capabilities need an entry page")
	}
	names := map[string]bool{}
	for i, a := range m.Actions {
		if !ActionName.MatchString(a.Name) {
			return fmt.Errorf("actions[%d].name %q is not an action name", i, a.Name)
		}
		if names[a.Name] {
			return fmt.Errorf("action %q declared twice", a.Name)
		}
		names[a.Name] = true
		if strings.TrimSpace(a.Title) == "" || utf8.RuneCountInString(a.Title) > 200 {
			return fmt.Errorf("action %q needs a title (at most 200 characters)", a.Name)
		}
		if utf8.RuneCountInString(a.Description) > 2000 {
			return fmt.Errorf("action %q: description is at most 2000 characters", a.Name)
		}
		if len(a.Roles) > 20 {
			return fmt.Errorf("action %q: at most 20 roles", a.Name)
		}
		if err := a.Target.validate(); err != nil {
			return fmt.Errorf("action %q: %w", a.Name, err)
		}
		if a.Schedulable && a.Target.Kind != TargetHostRun {
			return fmt.Errorf("action %q: only a host.run can be schedulable", a.Name)
		}
		for i, r := range a.Roles {
			if !Name.MatchString(r) {
				return fmt.Errorf("action %q: role %q is not a lowercase name", a.Name, r)
			}
			if slices.Contains(a.Roles[:i], r) {
				return fmt.Errorf("action %q: role %q listed twice", a.Name, r)
			}
		}
	}
	return nil
}

func (t Target) validate() error {
	switch t.Kind {
	case TargetHostRun:
		if !Name.MatchString(t.Agent) {
			return fmt.Errorf("host.run needs an agent name")
		}
		if t.Decision != "" || t.URL != "" {
			return fmt.Errorf("host.run takes only an agent")
		}
	case TargetEERDecision:
		if t.Decision != "approve" && t.Decision != "reject" {
			return fmt.Errorf("eer.decision needs decision approve or reject")
		}
		if t.Agent != "" || t.URL != "" {
			return fmt.Errorf("eer.decision takes only a decision")
		}
	case TargetWebhook:
		if err := checkURL(t.URL); err != nil {
			return fmt.Errorf("webhook url: %w", err)
		}
		if t.Agent != "" || t.Decision != "" {
			return fmt.Errorf("webhook takes only a url")
		}
	default:
		return fmt.Errorf("unknown target kind %q", t.Kind)
	}
	return nil
}

// urlShape is the contract's pattern of an address (AppEntry.url, Target.url), where white space is what ECMA-262 calls so: url.Parse alone lets a space
// in the path, an empty fragment and a scheme in upper case pass.
var urlShape = regexp.MustCompile(`^(https://|http://(localhost|127\.0\.0\.1|\[::1\])(:[0-9]+)?/?)[^\s\v\p{Z}\x{FEFF}#]*$`)

func checkURL(raw string) error {
	if utf8.RuneCountInString(raw) > 2048 {
		return fmt.Errorf("at most 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q is not an absolute URL", raw)
	}
	if u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%q must not carry credentials or a fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if h != "localhost" && h != "127.0.0.1" && h != "::1" {
			return fmt.Errorf("%q: plain http only for loopback", raw)
		}
	default:
		return fmt.Errorf("%q: scheme must be https", raw)
	}
	if !urlShape.MatchString(raw) {
		return fmt.Errorf("%q must begin with https:// (http:// for loopback) in lower case and hold no white space and no #", raw)
	}
	return nil
}

// Action finds an action by name.
func (m *Manifest) Action(name string) (*ActionContract, bool) {
	for i := range m.Actions {
		if m.Actions[i].Name == name {
			return &m.Actions[i], true
		}
	}
	return nil, false
}

// Has reports whether the manifest requests capability c.
func (m *Manifest) Has(c string) bool {
	for _, x := range m.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

// Release is a published, immutable app version.
type Release struct {
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Digest      string      `json:"digest"`
	Status      string      `json:"status"` // published | revoked
	Manifest    Manifest    `json:"manifest"`
	PublishedBy string      `json:"publishedBy"`
	PublishedAt time.Time   `json:"publishedAt"`
	Revocation  *Revocation `json:"revocation,omitempty"`
}

// Revocation records who withdrew a release and why.
type Revocation struct {
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// Installation is an app release installed into a workspace.
type Installation struct {
	ID          string          `json:"installationId"`
	WorkspaceID string          `json:"workspaceId"`
	App         string          `json:"app"`
	Version     string          `json:"version"`
	Config      json.RawMessage `json:"config"`
	Revision    int             `json:"revision"`
	InstalledBy string          `json:"installedBy"`
	InstalledAt time.Time       `json:"installedAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	// Release status of the installed version (a revoked release stays installed but cannot be used).
	ReleaseStatus string `json:"releaseStatus"`
}

// Inbox item kinds, priorities and statuses (D3).
const (
	ItemApproval     = "approval"
	ItemTask         = "task"
	ItemRun          = "run"
	ItemNotification = "notification"

	ItemOpen      = "open"
	ItemResolved  = "resolved"
	ItemWithdrawn = "withdrawn"
)

// Ref points at the authoritative object an item is about.
type Ref struct {
	System string `json:"system"` // eer | host | cmi | app:<name> | external
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	URL    string `json:"url,omitempty"`
}

// ItemAction is an action a member may take from an item: an app's action with a preset input.
type ItemAction struct {
	App    string          `json:"app"`
	Action string          `json:"action"`
	Label  string          `json:"label,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"` // merged under the member's input; the member's fields win
}

// Assignees narrow who sees an item; both empty = every member of the workspace.
type Assignees struct {
	Subjects []string `json:"subjects"`
	Roles    []string `json:"roles"`
}

// Resolution is how the producer closed an item.
type Resolution struct {
	Outcome string    `json:"outcome"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
	Note    string    `json:"note,omitempty"`
}

// InboxItem is one entry of a workspace's work inbox.
type InboxItem struct {
	ID          string       `json:"itemId"`
	WorkspaceID string       `json:"workspaceId"`
	Producer    string       `json:"producer"`
	ExternalRef string       `json:"externalRef"`
	Kind        string       `json:"kind"`
	Title       string       `json:"title"`
	Summary     string       `json:"summary,omitempty"`
	Ref         Ref          `json:"ref"`
	Assignees   Assignees    `json:"assignees"`
	Priority    string       `json:"priority"`
	DueAt       *time.Time   `json:"dueAt,omitempty"`
	Actions     []ItemAction `json:"actions"`
	Entities    []Entity     `json:"entities"`
	Status      string       `json:"status"`
	Resolution  *Resolution  `json:"resolution,omitempty"`
	// The web sources of a finished run and the numbers its answer cites that are none of them (D29); absent
	// when the run left none. Whoever may see the item sees them.
	Sources             []RunSource `json:"sources,omitempty"`
	UnverifiedCitations []int       `json:"unverifiedCitations,omitempty"`
	// 1.13.0 of idp.telos.host (D32): the knowledge sources of the run, and the numbers its answer cites that the
	// thread did give but this run's lists do not hold (to check, unlike the unverified ones, which nobody gave)
	KnowledgeSources  []KnowledgeSource `json:"knowledgeSources,omitempty"`
	UnlistedCitations []int             `json:"unlistedCitations,omitempty"`
	Version           int               `json:"version"`
	CreatedAt         time.Time         `json:"createdAt"`
	UpdatedAt         time.Time         `json:"updatedAt"`
	// The caller's own marks.
	ReadAt     *time.Time `json:"readAt,omitempty"`
	ArchivedAt *time.Time `json:"archivedAt,omitempty"`
}

// WorkContext is what a member is working on in a workspace (D5).
type WorkContext struct {
	WorkspaceID string    `json:"workspaceId"`
	Subject     string    `json:"subject"`
	Entities    []Entity  `json:"entities"`
	App         string    `json:"app,omitempty"`
	Thread      string    `json:"thread,omitempty"`
	ItemID      string    `json:"itemId,omitempty"`
	Version     int       `json:"version"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// Invocation statuses.
const (
	InvocationSucceeded = "succeeded"
	InvocationFailed    = "failed"
)

// Invocation records an action a member invoked and what became of it (D4).
type Invocation struct {
	ID          string          `json:"invocationId"`
	WorkspaceID string          `json:"workspaceId"`
	Subject     string          `json:"subject"`
	App         string          `json:"app"`
	AppVersion  string          `json:"appVersion"`
	Action      string          `json:"action"`
	ItemID      string          `json:"itemId,omitempty"`
	InputDigest string          `json:"inputDigest"`
	Target      Target          `json:"target"`
	Status      string          `json:"status"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       *Problem        `json:"error,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	// Files are what a host.run invocation sent with the run, in the order sent (D41). Not part of the object the API returns: the store
	// writes them with the invocation, in the same transaction.
	Files []RunFile `json:"-"`
}

// RunFile is one file the Workspace sent with a run (D41): Position is its place in the run's attachment list as sent, 1-based.
type RunFile struct {
	Position   int
	FileID     string
	Name       string
	MediaType  string
	Withheld   bool // idp-host held the file back (D43 of idp-host)
	Unopenable bool // the assistant could not open it
	// Extra (on the run's first file only): positions past the end of the run's files, for the attachment numbers of idp-host that are none of the files it kept
	Extra []int
}

// RunFileView is what the API says of a file of a past run: position, name and type, never an id or content.
type RunFileView struct {
	Position  int    `json:"position"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
	// Withheld is only written when true: idp-host held the file back from the run, and its attachment:N numbers count the files it kept
	Withheld bool `json:"withheld,omitempty"`
}

// Conversation is what the workspace itself knows of a member's conversation with an agent (D22): the
// idp-host thread the member's host.run invocations from this workspace named, and when. The messages
// are idp-host's and are read from it.
type Conversation struct {
	ThreadID  string    `json:"threadId"`
	App       string    `json:"app"`
	Action    string    `json:"action"`
	Agent     string    `json:"agent"`
	Runs      int       `json:"runs"`
	FirstAt   time.Time `json:"firstAt"`
	LastAt    time.Time `json:"lastAt"`
	LastRunID string    `json:"lastRunId"`
}

// ConversationDeletion is the progress of deleting one conversation (H6, D37): the member asked, and a durable job does the rest. status is
// "deleting" while the job works or retries, "awaiting_session" while idp-host needs a credential of the member's that is no longer valid
// (the job goes on at the member's next request), and "done" when idp-host and this workspace no longer hold the conversation.
type ConversationDeletion struct {
	ThreadID    string     `json:"threadId"`
	Status      string     `json:"status"`
	RequestedAt time.Time  `json:"requestedAt"`
	DoneAt      *time.Time `json:"doneAt,omitempty"`
}

// ErasureDomain is one purge domain of a subject erasure.
type ErasureDomain struct {
	Status string     `json:"status"` // pending | done | failed
	Rows   int        `json:"rows"`
	At     *time.Time `json:"at,omitempty"`
	Error  string     `json:"error,omitempty"`
}

// Erasure is the erasure of a subject (H6, D37): requested by one eraser, approved by another, the subject kept only as an HMAC.
// The record is kept for good as the record of the processing: it names the requester, the approver and the digest of the reason.
type Erasure struct {
	ID           string                   `json:"erasureId"`
	Status       string                   `json:"status"` // awaiting_approval | pending | running | verified | failed
	Domains      map[string]ErasureDomain `json:"domains"`
	RequestedBy  string                   `json:"requestedBy"`
	ApprovedBy   string                   `json:"approvedBy,omitempty"`
	ReasonSHA256 string                   `json:"reasonSha256"`
	Attempts     int                      `json:"attempts"`
	CreatedAt    time.Time                `json:"createdAt"`
	UpdatedAt    time.Time                `json:"updatedAt"`
}

// Problem is a stable error code with a safe message.
type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidEntities checks entity references.
func ValidEntities(es []Entity) error {
	if len(es) > 32 {
		return fmt.Errorf("at most 32 entities")
	}
	for _, e := range es {
		if !EntityType.MatchString(e.Type) || e.ID == "" || utf8.RuneCountInString(e.ID) > 256 {
			return fmt.Errorf("an entity needs a type and an id (at most 256 characters)")
		}
	}
	return nil
}

// MemberFile is a member's file as the workspace describes it (D23; contract MemberFile): never its content.
type MemberFile struct {
	ID          string    `json:"id"`
	Workspace   string    `json:"workspace"` // the workspace's name
	Name        string    `json:"name"`
	MediaType   string    `json:"mediaType"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256"`
	Source      string    `json:"source"` // upload | run:<runId>
	Sensitivity string    `json:"sensitivity"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// FileSourceUpload: the member uploaded the file; a run's deliverable has the source run:<runId>.
const FileSourceUpload = "upload"

// SurfaceRefresh is the body of POST /v1/workspaces/{ws}/runs/{run}/surface/refresh (ADR-0001 D54): what the member set on the surface's controls, by the
// path of the data model; null takes a value back; an empty set keeps what was set before. A value is an integer: nothing read from the data fits in it.
type SurfaceRefresh struct {
	Set map[string]*int64 `json:"set"`
}

// QuestionAnswer is the body of POST /v1/workspaces/{ws}/runs/{run}/tool-calls/{call}/answer (ADR-0001 D125): the member's answers to the agent's
// questions, one for each in their order, or a reply in the member's own words, or that they do not answer. Exactly one of the three.
type QuestionAnswer struct {
	Answers []OneAnswer `json:"answers,omitempty"`
	Reply   *string     `json:"reply,omitempty"`
	Skip    *bool       `json:"skip,omitempty"`
}

// OneAnswer: the numbers of the chosen options from 0 - their words are idp-host's to look up - and what the member wrote; neither: not answered.
type OneAnswer struct {
	Selected []int  `json:"selected,omitempty"`
	Text     string `json:"text,omitempty"`
}
