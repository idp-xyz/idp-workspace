package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"idp-workspace/internal/apptoken"
	"idp-workspace/internal/files"
	"idp-workspace/internal/workspace"
)

func ticketer(t *testing.T) *files.Ticketer {
	t.Helper()
	s, err := apptoken.Generate("https://workspace.example")
	if err != nil {
		t.Fatal(err)
	}
	return &files.Ticketer{Signer: s, TTL: time.Hour}
}

func withFiles(r Request) Request {
	r.Input = json.RawMessage(`{"message":"把报价改成第二版","files":["6f1c2a9e-8d4b-4c3a-9e21-0b7d5f3a8c41"]}`)
	r.FileFields = map[string]bool{"files": true}
	r.Files = []workspace.MemberFile{{ID: "6f1c2a9e-8d4b-4c3a-9e21-0b7d5f3a8c41", Name: "报价单.docx", MediaType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		Size: 48213, SHA256: strings.Repeat("3b", 32)}}
	return r
}

// D23: a host.run with files gives idp-host each file with a read ticket and a write ticket for deliveries, as RunOptions
// of the pinned idp.telos.host 1.13.0.
func TestHostRunGivesTheFilesWithTickets(t *testing.T) {
	var got seen
	srv := fake(t, 202, `{"runId":"ws_11111111222243338444555555555555","threadId":"thr_1","status":"QUEUED"}`, &got)
	tk := ticketer(t)
	d := &Dispatcher{Host: &Downstream{Endpoint: srv.URL, Auth: AuthForward}, Tickets: tk, DeliverFiles: 3, DeliverBytes: 1 << 20}
	r := withFiles(req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "office-assistant"}, ""))
	r.Principal.TokenSubject = "alice-sub" // the token's sub, when the workspace names members by another claim
	if _, f := d.Dispatch(context.Background(), r); f != nil {
		t.Fatal(f)
	}
	if m := got.body["messages"].([]any)[0].(map[string]any)["content"]; m != "把报价改成第二版" {
		t.Fatalf("the message is %v", m)
	}
	props := got.body["forwardedProps"].(map[string]any)
	atts := props["idp.host/attachments"].([]any)
	a := atts[0].(map[string]any)
	if len(atts) != 1 || a["ref"] != r.Files[0].ID || a["name"] != "报价单.docx" || a["size"] != 48213.0 {
		t.Fatalf("%v", atts)
	}
	read, err := tk.Open(a["ticket"].(string))
	if err != nil || read.Kind != files.KindRead || read.File != r.Files[0].ID || read.Owner != "alice" || read.Caller != "alice-sub" || read.Tenant != "t1" || read.Run != "ws_11111111222243338444555555555555" {
		t.Fatalf("%+v %v", read, err)
	}
	write, err := tk.Open(props["idp.host/delivery"].(map[string]any)["ticket"].(string))
	if err != nil || write.Kind != files.KindWrite || write.Workspace != "w1" || write.MaxFiles != 3 || write.MaxBytes != 1<<20 || write.Run != read.Run {
		t.Fatalf("%+v %v", write, err)
	}
	// what the workspace sends is RunOptions of the contract it pins
	raw, err := os.ReadFile("../../tests/contracts/idp.telos.host/1.17.0/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:idp:telos:host:1.13.0", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("urn:idp:telos:host:1.13.0#/$defs/RunOptions")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(props)
	v, _ := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err := s.Validate(v); err != nil {
		t.Fatalf("the workspace's run options are not idp.telos.host 1.13.0 RunOptions: %v", err)
	}
}

func TestHostRunWithoutTicketsTakesNoFiles(t *testing.T) {
	var got seen
	srv := fake(t, 202, `{"runId":"r","threadId":"t","status":"QUEUED"}`, &got)
	d := &Dispatcher{Host: &Downstream{Endpoint: srv.URL, Auth: AuthForward}}
	if _, f := d.Dispatch(context.Background(), withFiles(req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "a"}, ""))); f == nil || f.Code != "TARGET_UNSUPPORTED" {
		t.Fatalf("files went to a run without tickets: %v", f)
	}
	if _, f := d.Dispatch(context.Background(), req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "a"}, `{"message":"hi"}`)); f != nil {
		t.Fatal(f)
	}
	if _, ok := got.body["forwardedProps"]; ok {
		t.Fatalf("file options without a ticketer: %v", got.body)
	}
	// with a ticketer and no file, the run may still deliver
	d.Tickets = ticketer(t)
	if _, f := d.Dispatch(context.Background(), req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "a"}, `{"message":"hi"}`)); f != nil {
		t.Fatal(f)
	}
	props := got.body["forwardedProps"].(map[string]any)
	if _, ok := props["idp.host/attachments"]; ok || props["idp.host/delivery"] == nil {
		t.Fatalf("%v", props)
	}
}

// D28: idp-host learns how each file is classified, and what the run delivers is classified like the highest of them.
func TestHostRunSaysHowTheFilesAreClassified(t *testing.T) {
	var got seen
	srv := fake(t, 202, `{"runId":"ws_1","threadId":"thr_1","status":"QUEUED"}`, &got)
	tk := ticketer(t)
	d := &Dispatcher{Host: &Downstream{Endpoint: srv.URL, Auth: AuthForward}, Tickets: tk}
	r := withFiles(req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "office-assistant"}, ""))
	r.Input = json.RawMessage(`{"message":"x","files":["a","b","c"]}`)
	sum := strings.Repeat("3b", 32)
	r.Files = []workspace.MemberFile{
		{ID: "6f1c2a9e-8d4b-4c3a-9e21-0b7d5f3a8c41", Name: "a.txt", MediaType: "text/plain", Size: 1, SHA256: sum, Sensitivity: "internal"},
		{ID: "0c9d4e7a-51b2-4f6e-8a3d-2e6b9c1f7d05", Name: "b.txt", MediaType: "text/plain", Size: 1, SHA256: sum, Sensitivity: "confidential"},
		{ID: "a41f6b20-7e9c-4d18-b5a3-9f2c8e6d1b77", Name: "c.txt", MediaType: "text/plain", Size: 1, SHA256: sum, Sensitivity: "public"}}
	if _, f := d.Dispatch(context.Background(), r); f != nil {
		t.Fatal(f)
	}
	props := got.body["forwardedProps"].(map[string]any)
	atts := props["idp.host/attachments"].([]any)
	level := func(i int) any { return atts[i].(map[string]any)["sensitivity"] }
	// internal is what an absent level means: it is left out, so a host that only knows contract 1.8.0 still takes the file
	if len(atts) != 3 || level(0) != nil || level(1) != "confidential" || level(2) != "public" {
		t.Fatalf("%v", atts)
	}
	write, err := tk.Open(props["idp.host/delivery"].(map[string]any)["ticket"].(string))
	if err != nil || write.Sensitivity != "confidential" {
		t.Fatalf("what the run delivers is classified %q: %v", write.Sensitivity, err)
	}
	raw, err := os.ReadFile("../../tests/contracts/idp.telos.host/1.17.0/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:idp:telos:host:1.13.0", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("urn:idp:telos:host:1.13.0#/$defs/RunOptions")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(props)
	v, _ := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err := s.Validate(v); err != nil {
		t.Fatalf("the workspace's run options are not idp.telos.host 1.13.0 RunOptions: %v", err)
	}
	// a run that read nothing above internal delivers internal files: the ticket then says nothing
	r.Files = r.Files[:1]
	r.Input = json.RawMessage(`{"message":"x","files":["a"]}`)
	if _, f := d.Dispatch(context.Background(), r); f != nil {
		t.Fatal(f)
	}
	write, _ = tk.Open(got.body["forwardedProps"].(map[string]any)["idp.host/delivery"].(map[string]any)["ticket"].(string))
	if write.Sensitivity != "" {
		t.Fatalf("%q", write.Sensitivity)
	}
}

// ADR-0001 D40: with the switch on, each png or jpeg attachment gets a view ticket in its entry; nothing else does, and
// with the switch off what is sent is what it was before.
func TestViewTicketsAreIssuedOnlyForImagesAndOnlyWhenSwitchedOn(t *testing.T) {
	mk := func(on bool) (map[string]any, *files.Ticketer) {
		var got seen
		srv := fake(t, 202, `{"runId":"ws_11111111222243338444555555555555","threadId":"thr_1","status":"QUEUED"}`, &got)
		tk := ticketer(t)
		tk.ViewTTL = 4 * time.Hour
		d := &Dispatcher{Host: &Downstream{Endpoint: srv.URL, Auth: AuthForward}, Tickets: tk, DeliverFiles: 3, DeliverBytes: 1 << 20, FileView: on}
		r := req(workspace.Target{Kind: workspace.TargetHostRun, Agent: "office-assistant"}, "")
		r.Input = json.RawMessage(`{"message":"look","files":["a","b","c","d","e"]}`)
		r.FileFields = map[string]bool{"files": true}
		h := strings.Repeat("3b", 32)
		r.Files = []workspace.MemberFile{
			{ID: "a", Name: "a.png", MediaType: "image/png", Size: 10, SHA256: h, Sensitivity: "confidential"},
			{ID: "b", Name: "b.jpg", MediaType: "image/jpeg", Size: 10, SHA256: h},
			{ID: "c", Name: "c.docx", MediaType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", Size: 10, SHA256: h},
			{ID: "d", Name: "d.pdf", MediaType: "application/pdf", Size: 10, SHA256: h},
			{ID: "e", Name: "e.webp", MediaType: "image/webp", Size: 10, SHA256: h},
		}
		if _, f := d.Dispatch(context.Background(), r); f != nil {
			t.Fatal(f)
		}
		return got.body["forwardedProps"].(map[string]any), tk
	}
	props, tk := mk(true)
	atts := props["idp.host/attachments"].([]any)
	for i, want := range []bool{true, true, false, false, false} {
		a := atts[i].(map[string]any)
		vt, has := a["viewTicket"].(string)
		if has != want {
			t.Fatalf("attachment %d (%v): viewTicket present = %v", i, a["name"], has)
		}
		if !want {
			continue
		}
		v, err := tk.Open(vt)
		read, _ := tk.Open(a["ticket"].(string))
		if err != nil || v.Kind != files.KindView || v.File != a["ref"] || v.Run != read.Run || v.Owner != read.Owner || v.Caller != read.Caller || v.ID == read.ID {
			t.Fatalf("%+v %v", v, err)
		}
		if v.Sensitivity != map[int]string{0: "confidential", 1: ""}[i] {
			t.Fatalf("attachment %d: the ticket says %q", i, v.Sensitivity)
		}
		if !v.Expires.After(read.Expires.Add(2 * time.Hour)) {
			t.Fatalf("the view ticket has its own lifetime: %v vs %v", v.Expires, read.Expires)
		}
	}
	// the contract of the pinned idp.telos.host accepts what is sent
	raw, err := os.ReadFile("../../tests/contracts/idp.telos.host/1.17.0/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:idp:telos:host:1.17.0", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("urn:idp:telos:host:1.17.0#/$defs/RunOptions")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(props)
	v, _ := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err := s.Validate(v); err != nil {
		t.Fatalf("the options are not RunOptions of idp.telos.host 1.17.0: %v", err)
	}

	// switched off: byte-identical to what was sent before the switch existed (tickets masked: they are random)
	off, _ := mk(false)
	ob, _ := json.Marshal(off)
	masked := regexp.MustCompile(`"ticket":"[^"]*"`).ReplaceAllString(string(ob), `"ticket":"T"`)
	want := `{"idp.host/attachments":[` +
		`{"mediaType":"image/png","name":"a.png","ref":"a","sensitivity":"confidential","sha256":"` + strings.Repeat("3b", 32) + `","size":10,"ticket":"T"},` +
		`{"mediaType":"image/jpeg","name":"b.jpg","ref":"b","sha256":"` + strings.Repeat("3b", 32) + `","size":10,"ticket":"T"},` +
		`{"mediaType":"application/vnd.openxmlformats-officedocument.wordprocessingml.document","name":"c.docx","ref":"c","sha256":"` + strings.Repeat("3b", 32) + `","size":10,"ticket":"T"},` +
		`{"mediaType":"application/pdf","name":"d.pdf","ref":"d","sha256":"` + strings.Repeat("3b", 32) + `","size":10,"ticket":"T"},` +
		`{"mediaType":"image/webp","name":"e.webp","ref":"e","sha256":"` + strings.Repeat("3b", 32) + `","size":10,"ticket":"T"}],` +
		`"idp.host/delivery":{"ticket":"T"}}`
	if masked != want {
		t.Fatalf("with the switch off the options changed:\n got %s\nwant %s", masked, want)
	}
}
