package workspace_test

// The published contract idp.telos.workspace (idp-contracts/idp.telos.workspace/<version>) is
// produced here. api/contracts/schema.json is written by hand; these tests prove it describes exactly
// the objects this package defines and the API serves. api/contracts/examples.json is generated from
// Go values (go test ./internal/workspace -run TestContract -update) and checked on every run.

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"idp-workspace/internal/connections"
	"idp-workspace/internal/workspace"
)

var update = flag.Bool("update", false, "regenerate api/contracts/examples.json from the Go values")

const (
	contractDir = "../../api/contracts"
	contractID  = "urn:idp:telos:workspace:1.11.0"
)

type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external reference %q is not loaded", url)
}

type contract struct {
	t    *testing.T
	c    *jsonschema.Compiler
	defs map[string]*jsonschema.Schema
	raw  map[string]any
}

func loadContract(t *testing.T) *contract {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(contractDir, "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(noLoader{})
	c.AssertFormat()
	if err := c.AddResource(contractID, doc); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	return &contract{t: t, c: c, defs: map[string]*jsonschema.Schema{}, raw: raw}
}

func (k *contract) schema(def string) *jsonschema.Schema {
	if s := k.defs[def]; s != nil {
		return s
	}
	loc := contractID
	if def != "" {
		loc += "#/$defs/" + def
	}
	s, err := k.c.Compile(loc)
	if err != nil {
		k.t.Fatalf("compile %s: %v", loc, err)
	}
	k.defs[def] = s
	return s
}

var roots = map[string]bool{"Workspace": true, "AppManifest": true, "AppRelease": true, "Installation": true, "InboxItem": true, "WorkContext": true, "Invocation": true, "BridgeMessage": true, "Problem": true, "MemberFile": true, "ConnectionList": true, "ConnectionAuthorization": true, "ConnectionResult": true, "KnowledgeBaseList": true, "ConversationDeletion": true, "Erasure": true, "SurfaceRefresh": true, "QuestionAnswer": true,
	"Schedule": true, "ScheduleFiring": true, "ScheduleList": true, "ScheduleFirings": true, "ScheduleGrant": true, "ScheduleAdminView": true}

func (k *contract) validate(def string, raw []byte) error {
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if err := k.schema(def).Validate(inst); err != nil {
		return fmt.Errorf("%s: %w", def, err)
	}
	if roots[def] {
		if err := k.schema("").Validate(inst); err != nil {
			return fmt.Errorf("root oneOf rejects a valid %s: %w", def, err)
		}
	}
	return nil
}

var at = time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)

const (
	wsID   = "0a1b2c3d-0000-4000-8000-000000000001"
	itemID = "1b2c3d4e-0000-4000-8000-000000000002"
	instID = "2c3d4e5f-0000-4000-8000-000000000003"
	invID  = "3d4e5f60-0000-4000-8000-000000000004"
	inv2ID = "4e5f6071-0000-4000-8000-000000000005"
)

func exampleManifest() workspace.Manifest {
	return workspace.Manifest{SchemaVersion: workspace.ManifestSchemaVersion, Name: "orders", Version: "1.2.0", Title: "Orders", Description: "Order desk: holds, reviews and approvals.",
		Publisher: "IDP Parcel", Entry: &workspace.Entry{URL: "https://orders.apps.example/workspace"},
		Capabilities: []string{workspace.CapContextRead, workspace.CapContextWrite, workspace.CapActionsInvoke, workspace.CapInboxRead, workspace.CapNotify, workspace.CapIdentityToken},
		Actions: []workspace.ActionContract{
			{Name: "order.review", Title: "Ask the order assistant", Input: json.RawMessage(`{"type":"object","required":["message"],"properties":{"message":{"type":"string","minLength":1,"maxLength":4000}},"additionalProperties":false}`),
				Target: workspace.Target{Kind: workspace.TargetHostRun, Agent: "order-assistant"}, Schedulable: true},
			{Name: "approval.approve", Title: "Approve", Input: json.RawMessage(`{"type":"object","properties":{"executionId":{"type":"string"}},"additionalProperties":false}`),
				Target: workspace.Target{Kind: workspace.TargetEERDecision, Decision: "approve"}, Roles: []string{"approver"}, Confirm: true},
			{Name: "approval.reject", Title: "Reject", Input: json.RawMessage(`{"type":"object","properties":{"executionId":{"type":"string"}},"additionalProperties":false}`),
				Target: workspace.Target{Kind: workspace.TargetEERDecision, Decision: "reject"}, Roles: []string{"approver"}, Confirm: true},
			{Name: "order.hold", Title: "Put an order on hold", Input: json.RawMessage(`{"type":"object","required":["orderId","reason"],"properties":{"orderId":{"type":"string","pattern":"^[0-9]+$"},"reason":{"type":"string","maxLength":500}},"additionalProperties":false}`),
				Target: workspace.Target{Kind: workspace.TargetWebhook, URL: "https://orders.apps.example/hooks/hold"}}},
		Config: &workspace.ConfigSpec{Schema: json.RawMessage(`{"type":"object","required":["region"],"properties":{"region":{"enum":["us","eu"]}},"additionalProperties":false}`)}}
}

func exampleItem() workspace.InboxItem {
	due := at.Add(4 * time.Hour)
	return workspace.InboxItem{ID: itemID, WorkspaceID: wsID, Producer: "svc-eer", ExternalRef: "execution:7f3a/approval", Kind: workspace.ItemApproval,
		Title: "Approve the refund for order 1001", Summary: "Refund of 420.00 USD exceeds the agent's limit.",
		Ref:       workspace.Ref{System: "eer", Kind: "execution", ID: "execution:7f3a", URL: "https://eer.example/executions/execution:7f3a"},
		Assignees: workspace.Assignees{Subjects: []string{}, Roles: []string{"approver"}}, Priority: "high", DueAt: &due,
		Actions:  []workspace.ItemAction{{App: "orders", Action: "approval.approve", Label: "Approve"}, {App: "orders", Action: "approval.reject", Label: "Reject"}},
		Entities: []workspace.Entity{{Type: "order", ID: "1001"}}, Status: workspace.ItemOpen, Version: 1, CreatedAt: at, UpdatedAt: at}
}

// exampleRunItem is the item of a finished run that read the web (D29): one source the answer cites, one it does not
// (found by a search, never read), and a number the answer cites that is no source.
func exampleRunItem() workspace.InboxItem {
	read := at.Add(-2 * time.Minute)
	return workspace.InboxItem{ID: "5f6071a2-0000-4000-8000-000000000006", WorkspaceID: wsID, Producer: "idp-workspace", ExternalRef: "run:ws_7f3a1c2e5b6d4c8e9f0123456789abcd", Kind: workspace.ItemRun,
		Title: "Ask the order assistant — finished", Summary: "Customs hold times at the port are about two days [1]; the carrier's notice says four [7].",
		Ref:       workspace.Ref{System: "host", Kind: "run", ID: "ws_7f3a1c2e5b6d4c8e9f0123456789abcd"},
		Assignees: workspace.Assignees{Subjects: []string{"bob"}, Roles: []string{}}, Priority: "normal", Actions: []workspace.ItemAction{}, Entities: []workspace.Entity{},
		Sources: []workspace.RunSource{
			{N: 1, Title: "Customs clearance times — Port Authority", URL: "https://port.example/customs/times", FetchedAt: &read, SHA256: strings.Repeat("5d", 32), WebN: 1, Cited: true},
			{N: 2, Title: "Carrier notices", URL: "https://carrier.example/notices", WebN: 2}},
		KnowledgeSources: []workspace.KnowledgeSource{
			{N: 3, Title: "Returns policy", DocumentID: "doc_9f2c", Where: "Refunds > Limits", Source: "policies", Cited: true, Locator: &workspace.SourceLocator{Headings: []string{"Refunds", "Limits"}, Page: 3}},
			{N: 4, Title: "Rate sheet", DocumentID: "doc_1a07", Where: "sheet Q3 A12:F40", Locator: &workspace.SourceLocator{Sheet: "Q3", Range: "A12:F40"}},
			{N: 6, Title: "Order handbook", DocumentID: "doc_1b11"}},
		UnverifiedCitations: []int{7}, UnlistedCitations: []int{5}, Status: workspace.ItemOpen, Version: 3, CreatedAt: at.Add(-5 * time.Minute), UpdatedAt: at}
}

// exampleSchedules are a schedule that runs and one that three failures have paused, and firings of the first in different states.
func exampleSchedules() ([]workspace.Schedule, []workspace.ScheduleFiring) {
	const first, second = "6071a2b3-0000-4000-8000-000000000009", "71a2b3c4-0000-4000-8000-00000000000a"
	run := func(n string) (string, string) { return "ws_" + strings.Repeat(n, 32), "sch_" + strings.Repeat(n, 32) }
	started, ended, next := at.Add(4*time.Second), at.Add(3*time.Minute), at.Add(24*time.Hour)
	r1, t1 := run("a")
	r2, t2 := run("b")
	firings := []workspace.ScheduleFiring{
		{ID: "82b3c4d5-0000-4000-8000-00000000000b", ScheduleID: first, DueAt: at, Origin: workspace.FiringByTime, Status: workspace.FiringRunning, RunID: r1, ThreadID: t1, StartedAt: &started},
		{ID: "93c4d5e6-0000-4000-8000-00000000000c", ScheduleID: first, DueAt: at.Add(-time.Hour), Origin: workspace.FiringByHand, Status: workspace.FiringDone, RunID: r2, ThreadID: t2, StartedAt: &started, EndedAt: &ended},
		{ID: "a4d5e6f7-0000-4000-8000-00000000000d", ScheduleID: first, DueAt: at.Add(-24 * time.Hour), Origin: workspace.FiringByTime, Status: workspace.FiringSkipped, Code: workspace.FiringStillRunning, EndedAt: &ended},
	}
	return []workspace.Schedule{
		{ID: first, WorkspaceID: wsID, App: "orders", Action: "order.review", Name: "晨报", Input: json.RawMessage(`{"message":"昨天有哪些订单晚了？"}`), Rule: workspace.ScheduleRule{Days: []int{1, 2, 3, 4, 5}, At: []string{"09:00"}, TZ: "Asia/Shanghai"},
			Status: workspace.ScheduleActive, NextDue: &next, Version: 2, CreatedAt: at, UpdatedAt: at, Last: &firings[0]},
		{ID: second, WorkspaceID: wsID, App: "orders", Action: "order.review", Name: "月末汇总", Input: json.RawMessage(`{"message":"本月有多少订单？"}`), Rule: workspace.ScheduleRule{MonthDay: workspace.LastDay, At: []string{"08:00", "18:00"}, TZ: "Europe/Berlin"},
			Status: workspace.SchedulePaused, PausedCode: workspace.PausedFailures, Failures: 3, Version: 5, CreatedAt: at, UpdatedAt: at},
	}, firings
}

type example struct {
	Definition string          `json:"definition"`
	Value      json.RawMessage `json:"value"`
}

type examplesFile struct {
	Description string    `json:"description"`
	GeneratedBy string    `json:"generatedBy"`
	Examples    []example `json:"examples"`
}

func buildExamples(t *testing.T) []byte {
	t.Helper()
	var xs []example
	add := func(def string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		xs = append(xs, example{def, raw})
	}
	add("Workspace", workspace.Workspace{ID: wsID, Name: "us-ops", DisplayName: "US operations", CreatedBy: "alice", CreatedAt: at})
	m := exampleManifest()
	add("AppManifest", m)
	add("AppManifest", workspace.Manifest{SchemaVersion: workspace.ManifestSchemaVersion, Name: "notifier", Version: "0.1.0", Title: "Notifier", Publisher: "IDP",
		Capabilities: []string{}, Actions: []workspace.ActionContract{{Name: "notify", Title: "Notify the on-call", Input: json.RawMessage(`{"type":"object"}`),
			Target: workspace.Target{Kind: workspace.TargetWebhook, URL: "http://127.0.0.1:9000/notify"}}}})
	add("AppRelease", workspace.Release{Name: m.Name, Version: m.Version, Digest: "sha256:" + strings.Repeat("ab", 32), Status: "published", Manifest: m, PublishedBy: "alice", PublishedAt: at})
	add("AppRelease", workspace.Release{Name: m.Name, Version: "1.1.0", Digest: "sha256:" + strings.Repeat("cd", 32), Status: "revoked", Manifest: func() workspace.Manifest { x := exampleManifest(); x.Version = "1.1.0"; return x }(),
		PublishedBy: "alice", PublishedAt: at.Add(-72 * time.Hour), Revocation: &workspace.Revocation{By: "alice", At: at.Add(-time.Hour), Reason: "approves without the amount check"}})
	add("Installation", workspace.Installation{ID: instID, WorkspaceID: wsID, App: "orders", Version: "1.2.0", Config: json.RawMessage(`{"region":"us"}`), Revision: 2,
		InstalledBy: "alice", InstalledAt: at.Add(-24 * time.Hour), UpdatedAt: at, ReleaseStatus: "published"})
	add("InboxItem", exampleItem())
	read := at.Add(time.Hour)
	done := exampleItem()
	done.Status, done.Version, done.UpdatedAt, done.ReadAt = workspace.ItemResolved, 2, at.Add(2*time.Hour), &read
	done.Resolution = &workspace.Resolution{Outcome: "approved", By: "svc-eer", At: at.Add(2 * time.Hour), Note: "approved by bob in the workspace"}
	add("InboxItem", done)
	add("InboxItem", exampleRunItem())
	add("WorkContext", workspace.WorkContext{WorkspaceID: wsID, Subject: "bob", Entities: []workspace.Entity{{Type: "order", ID: "1001"}, {Type: "customer", ID: "carol"}},
		App: "orders", Thread: "thr_ops_42", ItemID: itemID, Version: 3, UpdatedAt: at})
	add("Invocation", workspace.Invocation{ID: invID, WorkspaceID: wsID, Subject: "bob", App: "orders", AppVersion: "1.2.0", Action: "approval.approve", ItemID: itemID,
		InputDigest: "sha256:" + strings.Repeat("0f", 32), Target: workspace.Target{Kind: workspace.TargetEERDecision, Decision: "approve"}, Status: workspace.InvocationSucceeded,
		Result: json.RawMessage(`{"accepted":true,"decision":"approved","httpStatus":202,"id":"execution:7f3a","kind":"execution","system":"eer"}`), CreatedAt: at.Add(time.Hour)})
	add("Invocation", workspace.Invocation{ID: inv2ID, WorkspaceID: wsID, Subject: "bob", App: "orders", AppVersion: "1.2.0", Action: "order.review",
		InputDigest: "sha256:" + strings.Repeat("1e", 32), Target: workspace.Target{Kind: workspace.TargetHostRun, Agent: "order-assistant"}, Status: workspace.InvocationFailed,
		Error: &workspace.Problem{Code: "TARGET_UNAVAILABLE", Message: "idp-host unreachable"}, CreatedAt: at.Add(time.Hour)})
	add("BridgeMessage", workspace.BridgeMessage{Protocol: workspace.BridgeProtocol, ID: "1", Type: workspace.BridgeRequest, Method: "bridge.hello", Params: json.RawMessage(`{"app":"orders","version":"1.2.0"}`)})
	add("BridgeMessage", workspace.BridgeMessage{Protocol: workspace.BridgeProtocol, ID: "1", Type: workspace.BridgeResponse,
		Result: json.RawMessage(`{"capabilities":["context.read","actions.invoke"],"locale":"zh-CN","protocol":"idp.bridge/v1","theme":"light","workspace":{"name":"us-ops","workspaceId":"` + wsID + `"}}`)})
	add("BridgeMessage", workspace.BridgeMessage{Protocol: workspace.BridgeProtocol, ID: "2", Type: workspace.BridgeRequest, Method: "actions.invoke", Params: json.RawMessage(`{"action":"order.hold","input":{"orderId":"1001","reason":"address check"}}`)})
	add("BridgeMessage", workspace.BridgeMessage{Protocol: workspace.BridgeProtocol, ID: "3", Type: workspace.BridgeResponse, Error: &workspace.Problem{Code: "CAPABILITY_DENIED", Message: "the app did not request inbox.read"}})
	add("BridgeMessage", workspace.BridgeMessage{Protocol: workspace.BridgeProtocol, ID: "4", Type: workspace.BridgeRequest, Method: "identity.token"})
	add("BridgeMessage", workspace.BridgeMessage{Protocol: workspace.BridgeProtocol, ID: "4", Type: workspace.BridgeResponse, Result: json.RawMessage(`{"expiresAt":"2026-11-04T09:05:00Z","token":"eyJhbGciOiJFUzI1NiJ9.e30.c2ln"}`)})
	add("BridgeMessage", workspace.BridgeMessage{Protocol: workspace.BridgeProtocol, Type: workspace.BridgeEvent, Event: "context.changed", Data: json.RawMessage(`{"entities":[{"id":"1002","type":"order"}],"version":4}`)})
	add("Problem", workspace.Problem{Code: "ACTION_NOT_OFFERED", Message: "the item does not offer orders/order.hold"})
	// D23: a file bob uploaded, and the file a run delivered to him
	add("MemberFile", workspace.MemberFile{ID: "6f1c2a9e-8d4b-4c3a-9e21-0b7d5f3a8c41", Workspace: "us-ops", Name: "报价单.docx", MediaType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		Size: 48213, SHA256: strings.Repeat("3b", 32), Source: workspace.FileSourceUpload, Sensitivity: "internal", CreatedAt: at, ExpiresAt: at.Add(30 * 24 * time.Hour)})
	add("MemberFile", workspace.MemberFile{ID: "7a2d3b0f-9e5c-4d4b-8f32-1c8e6a4b9d52", Workspace: "us-ops", Name: "报价单-修订.docx", MediaType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		Size: 49102, SHA256: strings.Repeat("4c", 32), Source: "run:ws_7f3a1c2e5b6d4c8e9f0123456789abcd", Sensitivity: "internal", CreatedAt: at.Add(time.Hour), ExpiresAt: at.Add(30*24*time.Hour + time.Hour)})
	// D30: the member's connected services. A connection of the member's own, one that needs authorizing again, and one an
	// operator sees with the reviewer account; what the connect and the callback answer
	add("ConnectionList", workspace.ConnectionList{Connections: []workspace.Connection{
		{ID: "github", Title: "GitHub", Status: workspace.ConnectionConnected, Scope: "repo read:user"},
		{ID: "notion", Title: "Notion", Status: workspace.ConnectionReauthorize, Reason: "insufficient_scope", Scope: "read_content"},
		{ID: "linear", Title: "Linear", Status: workspace.ConnectionNotConnected, Reviewer: &workspace.ConnectionAccount{Status: workspace.ConnectionConnected, Scope: "read"}},
		{ID: "docs", Title: "Public docs", Status: workspace.ConnectionNotRequired}}})
	add("ConnectionAuthorization", workspace.ConnectionAuthorization{URL: "https://github.example/login/oauth/authorize?response_type=code&client_id=https%3A%2F%2Fworkspace.example%2Foauth%2Fclient%2Fgithub.json&state=Qm9iJ3Mgc3RhdGUgaXMgbm90IGEgc2VjcmV0IGhlcmU"})
	add("ConnectionResult", workspace.ConnectionResult{Connection: "github", Status: workspace.ConnectionConnected, ReturnPath: "/connections"})
	add("ConnectionResult", workspace.ConnectionResult{Connection: "linear", Status: workspace.ConnectionConnected, ReturnPath: "/connections/linear", Reviewer: true})
	// D35: the knowledge bases the member manages
	add("KnowledgeBaseList", workspace.KnowledgeBaseList{KnowledgeBases: []workspace.KnowledgeBase{
		{Name: "ops-handbook", DisplayName: "运营手册", Scope: "team", Source: "ops-handbook", Status: "active", CanWrite: true, CanManage: true}, {Name: "company-policy", DisplayName: "公司制度", Scope: "tenant", Status: "archived", CanManage: true}, {Name: "personal-bob-1a2b3c", DisplayName: "我的知识库", Scope: "subject", Source: "member-notes", Status: "active", CanWrite: true}}})
	add("KnowledgeBaseList", workspace.KnowledgeBaseList{KnowledgeBases: []workspace.KnowledgeBase{}})
	// H6 (D37): deleting a conversation, and the erasure of a subject in its states
	finished := at.Add(3 * time.Second)
	add("ConversationDeletion", workspace.ConversationDeletion{ThreadID: "thr_ops_42", Status: "deleting", RequestedAt: at})
	add("ConversationDeletion", workspace.ConversationDeletion{ThreadID: "thr_ops_43", Status: "awaiting_session", RequestedAt: at})
	add("ConversationDeletion", workspace.ConversationDeletion{ThreadID: "thr_ops_44", Status: "done", RequestedAt: at, DoneAt: &finished})
	pending := map[string]workspace.ErasureDomain{}
	verified := map[string]workspace.ErasureDomain{}
	for _, dom := range []string{"files", "inbox", "marks", "contexts", "connections", "jobs", "audit", "invocations", "schedules", "verify"} {
		pending[dom] = workspace.ErasureDomain{Status: "pending"}
		verified[dom] = workspace.ErasureDomain{Status: "done", Rows: 2, At: &finished}
	}
	add("Erasure", workspace.Erasure{ID: "8a1b2c3d-0000-4000-8000-000000000007", Status: "awaiting_approval", Domains: pending, RequestedBy: "svc-eraser-1", ReasonSHA256: strings.Repeat("7e", 32), CreatedAt: at, UpdatedAt: at})
	add("Erasure", workspace.Erasure{ID: "8a1b2c3d-0000-4000-8000-000000000008", Status: "verified", Domains: verified, RequestedBy: "svc-eraser-1", ApprovedBy: "svc-eraser-2", ReasonSHA256: strings.Repeat("7e", 32), Attempts: 1, CreatedAt: at, UpdatedAt: finished})
	target := int64(41)
	add("SurfaceRefresh", workspace.SurfaceRefresh{Set: map[string]*int64{}})
	add("SurfaceRefresh", workspace.SurfaceRefresh{Set: map[string]*int64{"/targetPct": &target}})
	add("SurfaceRefresh", workspace.SurfaceRefresh{Set: map[string]*int64{"/targetPct": nil}})
	reply, skip := "先按上个月的口径算，下周再细分", true
	add("QuestionAnswer", workspace.QuestionAnswer{Answers: []workspace.OneAnswer{{Selected: []int{1}}, {Selected: []int{0, 2}, Text: "还有备件"}, {Text: "2026-12-24"}, {}}})
	add("QuestionAnswer", workspace.QuestionAnswer{Reply: &reply})
	add("QuestionAnswer", workspace.QuestionAnswer{Skip: &skip})
	// D129 to D132: a member's scheduled tasks, one of each state, their consent, and what an administrator sees
	schedules, firings := exampleSchedules()
	for _, x := range schedules {
		add("Schedule", x)
	}
	for _, x := range firings {
		add("ScheduleFiring", x)
	}
	add("ScheduleList", workspace.ScheduleList{Schedules: schedules})
	add("ScheduleList", workspace.ScheduleList{Schedules: []workspace.Schedule{}})
	add("ScheduleFirings", workspace.ScheduleFirings{Firings: firings})
	until := at.Add(90 * 24 * time.Hour)
	add("ScheduleGrant", workspace.ScheduleGrant{State: workspace.GrantNone})
	add("ScheduleGrant", workspace.ScheduleGrant{State: workspace.GrantActive, GrantedAt: &at, ExpiresAt: &until})
	add("ScheduleGrant", workspace.ScheduleGrant{State: workspace.GrantRefused, GrantedAt: &at, Held: true})
	add("ScheduleGrantStart", workspace.ScheduleGrantStart{URL: "https://login.example/realms/idp/protocol/openid-connect/auth?response_type=code&client_id=idp-workspace-schedules&scope=openid+offline_access&code_challenge_method=S256"})
	add("ScheduleAdminView", workspace.ScheduleAdminView{Members: []workspace.ScheduleMember{{Subject: "bob", Grant: workspace.GrantActive, Active: 1, Started: 2}},
		Schedules: []workspace.ScheduleOverview{{ID: schedules[0].ID, WorkspaceID: wsID, Subject: "bob", App: "orders", Action: "order.review", Status: workspace.ScheduleActive, NextDue: schedules[0].NextDue, LastDue: &firings[0].DueAt, LastStatus: firings[0].Status, Started: 2, CreatedAt: at},
			{ID: schedules[1].ID, WorkspaceID: wsID, Subject: "bob", App: "orders", Action: "order.review", Status: workspace.SchedulePaused, PausedCode: workspace.PausedFailures, Failures: 3, CreatedAt: at}}})
	f := examplesFile{Description: "idp.telos.workspace 1.11.0 的示例：每一个都是 idp-workspace 的 Go 值序列化的结果（API 返回或应用桥发送的形状）。", GeneratedBy: "go test ./internal/workspace -run TestContract -update", Examples: xs}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

func TestContractExamplesAreGeneratedAndValid(t *testing.T) {
	want := buildExamples(t)
	path := filepath.Join(contractDir, "examples.json")
	if *update {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	have, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(have, want) {
		t.Fatalf("%s is out of date; run: go test ./internal/workspace -run TestContract -update", path)
	}
	var f examplesFile
	if err := json.Unmarshal(have, &f); err != nil {
		t.Fatal(err)
	}
	k := loadContract(t)
	seen := map[string]int{}
	for i, x := range f.Examples {
		seen[x.Definition]++
		if err := k.validate(x.Definition, x.Value); err != nil {
			t.Errorf("example %d (%s): %v", i, x.Definition, err)
		}
		if x.Definition == "AppManifest" {
			var m workspace.Manifest
			dec := json.NewDecoder(bytes.NewReader(x.Value))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&m); err != nil {
				t.Errorf("example %d: %v", i, err)
			} else if err := m.Validate(); err != nil {
				t.Errorf("example %d: the implementation rejects the published manifest: %v", i, err)
			}
		}
	}
	for def := range roots {
		if seen[def] == 0 {
			t.Errorf("no example of %s", def)
		}
	}
}

// TestContractFieldsMatchGo: every definition is closed, its properties are exactly the struct's
// JSON fields, and its required list is exactly the fields serialized without omitempty.
func TestContractFieldsMatchGo(t *testing.T) {
	k := loadContract(t)
	defs := k.raw["$defs"].(map[string]any)
	closed := map[string]any{"Workspace": workspace.Workspace{}, "AppManifest": workspace.Manifest{}, "AppEntry": workspace.Entry{}, "ConfigSpec": workspace.ConfigSpec{},
		"ActionContract": workspace.ActionContract{}, "Target": workspace.Target{}, "Revocation": workspace.Revocation{}, "AppRelease": workspace.Release{},
		"Installation": workspace.Installation{}, "Ref": workspace.Ref{}, "Assignees": workspace.Assignees{}, "ItemAction": workspace.ItemAction{},
		"Resolution": workspace.Resolution{}, "Entity": workspace.Entity{}, "InboxItem": workspace.InboxItem{}, "WorkContext": workspace.WorkContext{},
		"Problem": workspace.Problem{}, "Invocation": workspace.Invocation{}, "BridgeMessage": workspace.BridgeMessage{}, "MemberFile": workspace.MemberFile{}, "RunSource": workspace.RunSource{}, "KnowledgeSource": workspace.KnowledgeSource{}, "Connection": workspace.Connection{}, "ConnectionAccount": workspace.ConnectionAccount{},
		"ConnectionList": workspace.ConnectionList{}, "ConnectionAuthorization": workspace.ConnectionAuthorization{}, "ConnectionResult": workspace.ConnectionResult{}, "KnowledgeBase": workspace.KnowledgeBase{}, "SourceLocator": workspace.SourceLocator{}, "KnowledgeBaseList": workspace.KnowledgeBaseList{}, "ConversationDeletion": workspace.ConversationDeletion{}, "Erasure": workspace.Erasure{}, "ErasureDomain": workspace.ErasureDomain{}, "SurfaceRefresh": workspace.SurfaceRefresh{}, "QuestionAnswer": workspace.QuestionAnswer{}, "OneAnswer": workspace.OneAnswer{},
		"Schedule": workspace.Schedule{}, "ScheduleRule": workspace.ScheduleRule{}, "ScheduleFiring": workspace.ScheduleFiring{}, "ScheduleList": workspace.ScheduleList{}, "ScheduleFirings": workspace.ScheduleFirings{}, "ScheduleGrant": workspace.ScheduleGrant{}, "ScheduleGrantStart": workspace.ScheduleGrantStart{},
		"ScheduleOverview": workspace.ScheduleOverview{}, "ScheduleMember": workspace.ScheduleMember{}, "ScheduleAdminView": workspace.ScheduleAdminView{}}
	for def, zero := range closed {
		d, ok := defs[def].(map[string]any)
		if !ok {
			t.Errorf("definition %s missing", def)
			continue
		}
		if d["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties must be false", def)
		}
		var fields, required []string
		rt := reflect.TypeOf(zero)
		for i := 0; i < rt.NumField(); i++ {
			name, opts, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
			if name == "-" || name == "" {
				continue
			}
			fields = append(fields, name)
			if !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero") {
				required = append(required, name)
			}
		}
		sort.Strings(fields)
		sort.Strings(required)
		var props, req []string
		for name := range d["properties"].(map[string]any) {
			props = append(props, name)
		}
		for _, r := range d["required"].([]any) {
			req = append(req, r.(string))
		}
		sort.Strings(props)
		sort.Strings(req)
		if !reflect.DeepEqual(props, fields) {
			t.Errorf("%s: schema properties %v, Go fields %v", def, props, fields)
		}
		if !reflect.DeepEqual(req, required) {
			t.Errorf("%s: schema required %v, Go always-serialized %v", def, req, required)
		}
	}
	if len(defs) != len(closed) {
		t.Errorf("schema has %d definitions, the test lists %d", len(defs), len(closed))
	}
}

func set(m map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	var cur any = m
	for i, p := range parts {
		last := i == len(parts)-1
		switch c := cur.(type) {
		case map[string]any:
			if last {
				if v == nil {
					delete(c, p)
				} else {
					c[p] = v
				}
				return
			}
			cur = c[p]
		case []any:
			n, _ := strconv.Atoi(p)
			if last {
				c[n] = v
				return
			}
			cur = c[n]
		}
	}
}

func mutate(t *testing.T, v any, path string, value any) []byte {
	t.Helper()
	raw, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	set(m, path, value)
	out, _ := json.Marshal(m)
	return out
}

// TestContractRejectsWhatTheWorkspaceRejects: documents the implementation refuses, the schema
// refuses too (manifests are checked against Manifest.Validate as well).
func TestContractRejectsWhatTheWorkspaceRejects(t *testing.T) {
	k := loadContract(t)
	m := exampleManifest()
	manifestCases := map[string]struct {
		path  string
		value any
	}{
		"wrong schemaVersion":    {"schemaVersion", "idp.workspace.app/v2"},
		"uppercase name":         {"name", "Orders"},
		"not semver":             {"version", "1.2"},
		"empty title":            {"title", ""},
		"plain http entry":       {"entry.url", "http://orders.example/"},
		"entry with fragment":    {"entry.url", "https://orders.example/#x"},
		"unknown capability":     {"capabilities.0", "storage.write"},
		"bad action name":        {"actions.0.name", "Order Review"},
		"input not object":       {"actions.0.input", map[string]any{"type": "string"}},
		"unknown target":         {"actions.0.target.kind", "email"},
		"host.run without agent": {"actions.0.target", map[string]any{"kind": "host.run"}},
		"decision maybe":         {"actions.1.target.decision", "maybe"},
		"webhook without url":    {"actions.3.target", map[string]any{"kind": "webhook"}},
		"mixed target":           {"actions.3.target", map[string]any{"kind": "webhook", "url": "https://x.example/h", "agent": "a"}},
		"bad role":               {"actions.1.roles.0", "Approver"},
		"config not object":      {"config.schema", map[string]any{"type": "array"}},
		"missing publisher":      {"publisher", nil},
		"unknown field":          {"extra", true},
	}
	for name, c := range manifestCases {
		raw := mutate(t, m, c.path, c.value)
		if err := k.validate("AppManifest", raw); err == nil {
			t.Errorf("manifest %s: schema accepts it", name)
		}
		var back workspace.Manifest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&back); err == nil {
			if err := back.Validate(); err == nil && name != "input not object" && name != "config not object" {
				t.Errorf("manifest %s: Manifest.Validate accepts it", name)
			}
		}
	}
	item := exampleItem()
	for name, c := range map[string]struct {
		path  string
		value any
	}{
		"unknown kind":     {"kind", "chat"},
		"bad priority":     {"priority", "critical"},
		"bad ref system":   {"ref.system", "erp"},
		"empty title":      {"title", ""},
		"unknown status":   {"status", "decided"},
		"version zero":     {"version", 0},
		"bad entity type":  {"entities.0.type", "Order"},
		"action bad app":   {"actions.0.app", "Orders"},
		"missing assignee": {"assignees", nil},
	} {
		if err := k.validate("InboxItem", mutate(t, item, c.path, c.value)); err == nil {
			t.Errorf("item %s: schema accepts it", name)
		}
	}
	for name, raw := range map[string]string{
		"request without method":   `{"protocol":"idp.bridge/v1","type":"request","id":"1"}`,
		"request with result":      `{"protocol":"idp.bridge/v1","type":"request","id":"1","method":"context.get","result":{}}`,
		"unknown method":           `{"protocol":"idp.bridge/v1","type":"request","id":"1","method":"token.get"}`,
		"response without outcome": `{"protocol":"idp.bridge/v1","type":"response","id":"1"}`,
		"response with both":       `{"protocol":"idp.bridge/v1","type":"response","id":"1","result":{},"error":{"code":"X","message":"x"}}`,
		"event with id":            `{"protocol":"idp.bridge/v1","type":"event","id":"1","event":"context.changed"}`,
		"unknown event":            `{"protocol":"idp.bridge/v1","type":"event","event":"token.changed"}`,
		"other protocol":           `{"protocol":"idp.bridge/v2","type":"event","event":"context.changed"}`,
	} {
		if err := k.validate("BridgeMessage", []byte(raw)); err == nil {
			t.Errorf("bridge %s: schema accepts it", name)
		}
	}
	for name, raw := range map[string]string{
		"failed without error":  `{"invocationId":"` + invID + `","workspaceId":"` + wsID + `","subject":"bob","app":"orders","appVersion":"1.2.0","action":"order.review","inputDigest":"sha256:` + strings.Repeat("0f", 32) + `","target":{"kind":"host.run","agent":"a"},"status":"failed","createdAt":"2026-11-04T09:00:00Z"}`,
		"succeeded with error":  `{"invocationId":"` + invID + `","workspaceId":"` + wsID + `","subject":"bob","app":"orders","appVersion":"1.2.0","action":"order.review","inputDigest":"sha256:` + strings.Repeat("0f", 32) + `","target":{"kind":"host.run","agent":"a"},"status":"succeeded","error":{"code":"X","message":"x"},"createdAt":"2026-11-04T09:00:00Z"}`,
		"digest without sha256": `{"invocationId":"` + invID + `","workspaceId":"` + wsID + `","subject":"bob","app":"orders","appVersion":"1.2.0","action":"order.review","inputDigest":"md5:00","target":{"kind":"host.run","agent":"a"},"status":"succeeded","createdAt":"2026-11-04T09:00:00Z"}`,
	} {
		if err := k.validate("Invocation", []byte(raw)); err == nil {
			t.Errorf("invocation %s: schema accepts it", name)
		}
	}
	// every bridge method and event the Go side knows is in the schema, and nothing else
	bm := k.raw["$defs"].(map[string]any)["BridgeMessage"].(map[string]any)["properties"].(map[string]any)
	enum := func(field string) []string {
		var out []string
		for _, x := range bm[field].(map[string]any)["enum"].([]any) {
			out = append(out, x.(string))
		}
		sort.Strings(out)
		return out
	}
	var methods, events []string
	for m := range workspace.BridgeMethods {
		methods = append(methods, m)
	}
	for e := range workspace.BridgeEvents {
		events = append(events, e)
	}
	sort.Strings(methods)
	sort.Strings(events)
	if !reflect.DeepEqual(enum("method"), methods) || !reflect.DeepEqual(enum("event"), events) {
		t.Errorf("bridge methods/events differ: schema %v %v, Go %v %v", enum("method"), enum("event"), methods, events)
	}
}

// TestContractAndGoAgreeOnWhatARunSourceIs: what the schema refuses in an item's sources the checks the store
// runs before it writes refuse too (D29), and what both accept is an item the example shows. An item with no
// sources has neither field.
func TestContractAndGoAgreeOnWhatARunSourceIs(t *testing.T) {
	k := loadContract(t)
	item := exampleRunItem()
	if err := k.validate("InboxItem", mutate(t, item, "sources", nil)); err != nil {
		t.Fatalf("an item without sources is valid: %v", err)
	}
	if raw, _ := json.Marshal(exampleItem()); strings.Contains(string(raw), "sources") || strings.Contains(string(raw), "unverifiedCitations") {
		t.Fatalf("an item without sources must not carry the fields: %s", raw)
	}
	long := strings.Repeat("a", workspace.MaxSourceTitle+1)
	many := make([]workspace.RunSource, workspace.MaxRunSources+1)
	for i := range many {
		many[i] = workspace.RunSource{N: i + 1, Title: "t", URL: "https://a.example/"}
	}
	cases := map[string]struct {
		sources    []workspace.RunSource
		unverified []int
	}{
		"n is zero":               {[]workspace.RunSource{{N: 0, Title: "t", URL: "https://a.example/"}}, nil},
		"n is above the bound":    {[]workspace.RunSource{{N: workspace.MaxSourceNumber + 1, Title: "t", URL: "https://a.example/"}}, nil},
		"an ftp address":          {[]workspace.RunSource{{N: 1, Title: "t", URL: "ftp://a.example/f"}}, nil},
		"a javascript address":    {[]workspace.RunSource{{N: 1, Title: "t", URL: "javascript:alert(1)"}}, nil},
		"an address with a space": {[]workspace.RunSource{{N: 1, Title: "t", URL: "https://a.example/a b"}}, nil},
		"a title over the bound":  {[]workspace.RunSource{{N: 1, Title: long, URL: "https://a.example/"}}, nil},
		"a short sha256":          {[]workspace.RunSource{{N: 1, Title: "t", URL: "https://a.example/", SHA256: "ab"}}, nil},
		"an uppercase sha256":     {[]workspace.RunSource{{N: 1, Title: "t", URL: "https://a.example/", SHA256: strings.Repeat("AB", 32)}}, nil},
		"101 sources":             {many, nil},
		"an unverified zero":      {nil, []int{0}},
		"a repeated unverified":   {nil, []int{3, 3}},
		"an unverified 1000000":   {nil, []int{1000000}},
	}
	for name, c := range cases {
		it := exampleRunItem()
		it.Sources, it.UnverifiedCitations = c.sources, c.unverified
		raw, _ := json.Marshal(it)
		if err := k.validate("InboxItem", raw); err == nil {
			t.Errorf("%s: the schema accepts it", name)
		}
		if err := workspace.ValidRunSources(c.sources, c.unverified); err == nil {
			t.Errorf("%s: the Go check accepts it", name)
		}
	}
	if err := workspace.ValidRunSources(item.Sources, item.UnverifiedCitations); err != nil {
		t.Errorf("the published example fails the Go check: %v", err)
	}
	kcases := map[string]struct {
		know     []workspace.KnowledgeSource
		unlisted []int
	}{
		"knowledge n is zero":        {[]workspace.KnowledgeSource{{N: 0, Title: "t", DocumentID: "d"}}, nil},
		"knowledge without document": {[]workspace.KnowledgeSource{{N: 1, Title: "t"}}, nil},
		"a document id over 128":     {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: strings.Repeat("d", 129)}}, nil},
		"a where over 1000":          {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: "d", Where: strings.Repeat("w", 1001)}}, nil},
		"a source over 64":           {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: "d", Source: strings.Repeat("s", 65)}}, nil},
		"a knowledge title over 300": {[]workspace.KnowledgeSource{{N: 1, Title: long, DocumentID: "d"}}, nil},
		"101 knowledge sources": func() struct {
			know     []workspace.KnowledgeSource
			unlisted []int
		} {
			k := make([]workspace.KnowledgeSource, 101)
			for i := range k {
				k[i] = workspace.KnowledgeSource{N: i + 1, Title: "t", DocumentID: "d"}
			}
			return struct {
				know     []workspace.KnowledgeSource
				unlisted []int
			}{k, nil}
		}(),
		"a locator with no field":         {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: "d", Locator: &workspace.SourceLocator{}}}, nil},
		"a locator range not like A1:B2":  {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: "d", Locator: &workspace.SourceLocator{Range: "a1:b2"}}}, nil},
		"a locator with 17 headings":      {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: "d", Locator: &workspace.SourceLocator{Headings: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15", "16", "17"}}}}, nil},
		"a locator with an empty heading": {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: "d", Locator: &workspace.SourceLocator{Headings: []string{""}}}}, nil},
		"a locator page over 2^30":        {[]workspace.KnowledgeSource{{N: 1, Title: "t", DocumentID: "d", Locator: &workspace.SourceLocator{Page: 1<<30 + 1}}}, nil},
		"an unlisted zero":                {nil, []int{0}},
		"a repeated unlisted":             {nil, []int{3, 3}},
		"an unlisted too high":            {nil, []int{1000000}},
	}
	for name, c := range kcases {
		it := exampleRunItem()
		it.KnowledgeSources, it.UnlistedCitations = c.know, c.unlisted
		raw, _ := json.Marshal(it)
		if err := k.validate("InboxItem", raw); err == nil {
			t.Errorf("%s: the schema accepts it", name)
		}
		if err := workspace.ValidRunEvidence(item.Sources, item.UnverifiedCitations, c.know, c.unlisted); err == nil {
			t.Errorf("%s: the Go check accepts it", name)
		}
	}
	if err := workspace.ValidRunEvidence(item.Sources, item.UnverifiedCitations, item.KnowledgeSources, item.UnlistedCitations); err != nil {
		t.Errorf("the published example fails the Go check: %v", err)
	}
	var extra map[string]any
	raw, _ := json.Marshal(item)
	_ = json.Unmarshal(raw, &extra)
	extra["sources"].([]any)[0].(map[string]any)["excerpt"] = "page text"
	raw, _ = json.Marshal(extra)
	if err := k.validate("InboxItem", raw); err == nil {
		t.Error("a source is closed: an excerpt is not part of it")
	}
}

// TestContractTakesOneFormOfAnAnswer (D125): what the relay refuses because it is not exactly one of the three, the schema refuses too.
func TestContractTakesOneFormOfAnAnswer(t *testing.T) {
	k := loadContract(t)
	for _, raw := range []string{`{}`, `{"reply":"x","skip":true}`, `{"answers":[{}],"reply":"x"}`, `{"answers":[{}],"skip":true}`, `{"skip":false}`, `{"answers":[]}`, `{"answers":[{"label":"x"}]}`} {
		if err := k.validate("QuestionAnswer", []byte(raw)); err == nil {
			t.Errorf("%s: the schema takes it", raw)
		}
	}
}

// TestContractAndGoAgreeOnARule (D130): what Check refuses the schema refuses, but for what a schema cannot say: how far apart two times are, and which
// time zones there are.
func TestContractAndGoAgreeOnARule(t *testing.T) {
	k := loadContract(t)
	for raw, want := range map[string]struct{ schema, check bool }{
		`{"days":[1,7],"at":["00:00","23:59"],"tz":"UTC"}`:                       {true, true},
		`{"days":[7,1],"at":["18:00","08:00"],"tz":"Asia/Shanghai"}`:             {true, true},
		`{"monthDay":28,"at":["09:00"],"tz":"America/Argentina/Buenos_Aires"}`:   {true, true},
		`{"monthDay":"last","at":["09:00"],"tz":"Europe/Berlin"}`:                {true, true},
		`{"days":[1],"at":["09:00","09:59"],"tz":"UTC"}`:                         {true, false},
		`{"days":[1],"at":["09:00"],"tz":"Mars/Base"}`:                           {true, false},
		`{"at":["09:00"],"tz":"UTC"}`:                                            {},
		`{"days":[],"at":["09:00"],"tz":"UTC"}`:                                  {},
		`{"days":[1],"monthDay":1,"at":["09:00"],"tz":"UTC"}`:                    {},
		`{"days":[0],"at":["09:00"],"tz":"UTC"}`:                                 {},
		`{"days":[8],"at":["09:00"],"tz":"UTC"}`:                                 {},
		`{"days":[1,1],"at":["09:00"],"tz":"UTC"}`:                               {},
		`{"monthDay":0,"at":["09:00"],"tz":"UTC"}`:                               {},
		`{"monthDay":29,"at":["09:00"],"tz":"UTC"}`:                              {},
		`{"monthDay":"first","at":["09:00"],"tz":"UTC"}`:                         {},
		`{"days":[1],"at":[],"tz":"UTC"}`:                                        {},
		`{"days":[1],"at":["01:00","03:00","05:00","07:00","09:00"],"tz":"UTC"}`: {},
		`{"days":[1],"at":["09:00","09:00"],"tz":"UTC"}`:                         {},
		`{"days":[1],"at":["9:00"],"tz":"UTC"}`:                                  {},
		`{"days":[1],"at":["24:00"],"tz":"UTC"}`:                                 {},
		`{"days":[1],"at":["09:00"],"tz":"+08:00"}`:                              {},
		`{"days":[1],"at":["09:00"],"tz":"Local"}`:                               {},
		`{"days":[1],"at":["09:00"],"tz":""}`:                                    {},
		`{"days":[1],"at":["09:00"],"tz":"UTC","cron":"* * * * *"}`:              {},
	} {
		if got := k.validate("ScheduleRule", []byte(raw)) == nil; got != want.schema {
			t.Errorf("%s: the schema says %v", raw, got)
		}
		var r workspace.ScheduleRule
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		if got := dec.Decode(&r) == nil && r.Check() == nil; got != want.check {
			t.Errorf("%s: Check says %v", raw, got)
		}
	}
}

// TestContractListsTheCodesOfTheSchedules (D131): the closed sets of the schema are those of the package.
func TestContractListsTheCodesOfTheSchedules(t *testing.T) {
	defs := loadContract(t).raw["$defs"].(map[string]any)
	for _, c := range []struct {
		def, prop string
		want      []string
	}{
		{"Schedule", "pausedCode", workspace.SchedulePausedCodes}, {"ScheduleOverview", "pausedCode", workspace.SchedulePausedCodes}, {"ScheduleFiring", "code", workspace.FiringCodes},
		{"ScheduleGrant", "state", workspace.GrantStates}, {"ScheduleMember", "grant", workspace.GrantStates},
	} {
		var got []string
		for _, v := range defs[c.def].(map[string]any)["properties"].(map[string]any)[c.prop].(map[string]any)["enum"].([]any) {
			got = append(got, v.(string))
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s.%s: the schema has %v, the package %v", c.def, c.prop, got, c.want)
		}
	}
}

// TestContractRejectsWhatTheConnectionsCheckRefuses (D30): what the Workspace refuses to show or to go back to, the schema
// refuses too; and a return path the Go check accepts is one the schema accepts.
func TestContractRejectsWhatTheConnectionsCheckRefuses(t *testing.T) {
	k := loadContract(t)
	list := workspace.ConnectionList{Connections: []workspace.Connection{{ID: "github", Title: "GitHub", Status: workspace.ConnectionConnected, Reviewer: &workspace.ConnectionAccount{Status: workspace.ConnectionNotConnected}}}}
	for name, c := range map[string]struct {
		path  string
		value any
	}{
		"an id with a slash":       {"connections.0.id", "a/b"},
		"an id that is an address": {"connections.0.id", "https://evil.example"},
		"a status of its own":      {"connections.0.status", "approved"},
		"a reviewer status":        {"connections.0.reviewer.status", "owner"},
		"a reason without a code":  {"connections.0.reason", "the third party said no"},
		"an empty title":           {"connections.0.title", ""},
		"an address field":         {"connections.0.url", "https://evil.example"},
	} {
		if err := k.validate("ConnectionList", mutate(t, list, c.path, c.value)); err == nil {
			t.Errorf("%s: the schema accepts it", name)
		}
	}
	// the Go side's fixed sets are the schema's
	conn := k.raw["$defs"].(map[string]any)["Connection"].(map[string]any)["properties"].(map[string]any)
	enum := func(field string) []string {
		var out []string
		for _, x := range conn[field].(map[string]any)["enum"].([]any) {
			out = append(out, x.(string))
		}
		sort.Strings(out)
		return out
	}
	keys := func(m map[string]bool) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	if !reflect.DeepEqual(enum("status"), keys(workspace.ConnectionStatuses)) || !reflect.DeepEqual(enum("reason"), keys(workspace.ConnectionReasons)) {
		t.Errorf("fixed sets differ: schema %v %v, Go %v %v", enum("status"), enum("reason"), keys(workspace.ConnectionStatuses), keys(workspace.ConnectionReasons))
	}
	for _, id := range []string{"github", "a_b-C9", strings.Repeat("a", 64)} {
		if !workspace.ConnectionIDPattern.MatchString(id) {
			t.Errorf("%q refused by Go", id)
		}
	}
	// where a connect comes back to
	for path, want := range map[string]bool{"/": true, "/connections": true, "/connections/github?from=chat": true, "//evil.example": false, "/\\evil.example": false, "https://evil.example": false,
		"evil.example": false, "/a b": false, "": false, "/é": false, "/%2F/evil.example": false} {
		res := workspace.ConnectionResult{Connection: "github", Status: workspace.ConnectionConnected, ReturnPath: path}
		raw, _ := json.Marshal(res)
		schemaOK := k.validate("ConnectionResult", raw) == nil
		if goOK := connections.ValidReturnPath(path); goOK && !schemaOK {
			t.Errorf("%q: Go accepts it, the schema does not", path)
		}
		if !want && schemaOK && (path == "//evil.example" || path == "/\\evil.example" || path == "https://evil.example" || path == "evil.example" || path == "/a b" || path == "") {
			t.Errorf("%q: the schema accepts it", path)
		}
		if connections.ValidReturnPath(path) != want {
			t.Errorf("%q: Go says %v", path, !want)
		}
	}
	for _, u := range []string{"javascript:alert(1)", "/relative", "", "data:text/html,x"} {
		if err := k.validate("ConnectionAuthorization", []byte(`{"url":`+strconv.Quote(u)+`}`)); err == nil {
			t.Errorf("an authorization address %q is accepted", u)
		}
	}
}

// TestTheContractTakesEveryCodeThatIsPassedOn (D95): the workspace's own codes and those of other systems have one shape, and the contract says it.
func TestTheContractTakesEveryCodeThatIsPassedOn(t *testing.T) {
	k := loadContract(t)
	for _, code := range []string{"surface.set_invalid", "NOT_FOUND", "access_denied", "HTTP_409", strings.Repeat("A", 64), strings.Repeat("A", 65), "", "a b", "a:b", "冲突"} {
		raw, _ := json.Marshal(workspace.Problem{Code: code, Message: "m"})
		if takes, passed := k.validate("Problem", raw) == nil, workspace.RelayedCode(code, 409) == code; takes != passed {
			t.Errorf("%q: the contract takes it: %v, it is passed on: %v", code, takes, passed)
		}
	}
}
