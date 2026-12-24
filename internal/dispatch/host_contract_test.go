package dispatch

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"idp-workspace/internal/workspace"
)

// (pinned at 1.25.0, which added RunMessage and AgentRun undeliveredMessages (idp-workspace D120 to D122); 1.23.0 added RunOptions earlierImages (D101); 1.17.0 added FileAttachment.viewTicket, 1.14.0 the knowledge sources' locator, idp-host D101.)
// TestHostContractPin is the consumer side of idp.telos.host (idp-telos-go ADR-0001 T3): the copy in
// tests/contracts/idp.telos.host/<version> is byte-identical to the registered one (checked by
// tools/platform.py matrix), every field the workspace reads of an AgentRun is required there, and
// the published examples decode into what the workspace reads.
func TestHostContractPin(t *testing.T) {
	dir := "../../tests/contracts/idp.telos.host/1.25.0/"
	var schema struct {
		Defs map[string]struct {
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	raw, err := os.ReadFile(dir + "schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	run := schema.Defs["AgentRun"]
	required := map[string]bool{}
	for _, r := range run.Required {
		required[r] = true
	}
	rt := reflect.TypeOf(hostRun{})
	for i := 0; i < rt.NumField(); i++ {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		if !required[name] {
			t.Errorf("the workspace reads AgentRun.%s, which idp.telos.host does not require", name)
		}
	}
	// the run statuses the workspace's follower treats as ends are the contract's terminal ones
	var status struct {
		Enum []string `json:"enum"`
	}
	_ = json.Unmarshal(run.Properties["status"], &status)
	for _, s := range []string{"QUEUED", "COMPLETED", "FAILED", "CANCELED"} {
		if !strings.Contains(strings.Join(status.Enum, ","), s) {
			t.Errorf("status %s is not in the contract: %v", s, status.Enum)
		}
	}
	var examples struct {
		Examples []struct {
			Definition string          `json:"definition"`
			Value      json.RawMessage `json:"value"`
		} `json:"examples"`
	}
	raw, err = os.ReadFile(dir + "examples.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, x := range examples.Examples {
		if x.Definition != "AgentRun" {
			continue
		}
		var r hostRun
		if err := json.Unmarshal(x.Value, &r); err != nil || r.RunID == "" || r.Status == "" || r.ThreadID == "" {
			t.Errorf("a published AgentRun does not give the workspace what it reads: %+v %v", r, err)
		}
		seen++
	}
	if seen == 0 {
		t.Fatal("no AgentRun example in the pinned contract")
	}
}

// TestHostContractPinKnowledgeLocator: every field the workspace reads of a knowledge source and of its locator is in the pinned
// idp.telos.host 1.14.0 (KnowledgeSource, SourceLocator), and the published examples with a locator are kept whole by the
// workspace's reader.
func TestHostContractPinKnowledgeLocator(t *testing.T) {
	dir := "../../tests/contracts/idp.telos.host/1.25.0/"
	raw, err := os.ReadFile(dir + "schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		ID   string `json:"$id"`
		Defs map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.ID != "urn:idp:telos:host:1.25.0" {
		t.Fatalf("the pin is %s", schema.ID)
	}
	// 1.17.0 (idp-workspace D40): the attachment's view ticket is a field of the contract
	var att struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	_ = json.Unmarshal(raw, &att)
	if _, ok := att.Defs["FileAttachment"].Properties["viewTicket"]; !ok {
		t.Error("FileAttachment.viewTicket is not in the pinned contract")
	}
	// 1.23.0 (idp-workspace D101): the images of earlier runs are an option of a run, each a reference and a view ticket
	if _, ok := att.Defs["RunOptions"].Properties["idp.host/earlierImages"]; !ok {
		t.Error("RunOptions idp.host/earlierImages is not in the pinned contract")
	}
	if p := att.Defs["EarlierImage"].Properties; len(p) != 2 || p["ref"] == nil || p["viewTicket"] == nil {
		t.Errorf("EarlierImage is not {ref, viewTicket} in the pinned contract: %v", p)
	}
	// 1.25.0 (idp-workspace D120 to D122): the answer to what a member says to a run, and what the run did not get, as the page reads them
	for def, names := range map[string][]string{"RunMessage": {"messageId", "state"}, "AgentRun": {"undeliveredMessages"}, "UndeliveredMessage": {"messageId", "content"}} {
		for _, name := range names {
			if _, ok := schema.Defs[def].Properties[name]; !ok {
				t.Errorf("%s.%s is not in the pinned contract", def, name)
			}
		}
	}
	fields := func(v any) (out []string) {
		rt := reflect.TypeOf(v)
		for i := 0; i < rt.NumField(); i++ {
			name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
			out = append(out, name)
		}
		return out
	}
	for _, c := range []struct {
		def string
		v   any
	}{{"KnowledgeSource", workspace.KnowledgeSource{}}, {"SourceLocator", workspace.SourceLocator{}}} {
		have := schema.Defs[c.def].Properties
		if len(have) == 0 {
			t.Fatalf("%s is not in the pinned contract", c.def)
		}
		for _, f := range fields(c.v) {
			if _, ok := have[f]; !ok {
				t.Errorf("the workspace reads %s.%s, which idp.telos.host does not publish", c.def, f)
			}
		}
		if len(have) != len(fields(c.v)) {
			t.Errorf("%s: the contract has %d properties, the workspace reads %d", c.def, len(have), len(fields(c.v)))
		}
	}
	var examples struct {
		Examples []struct {
			Definition string          `json:"definition"`
			Value      json.RawMessage `json:"value"`
		} `json:"examples"`
	}
	raw, err = os.ReadFile(dir + "examples.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	withLocator := 0
	for _, x := range examples.Examples {
		if x.Definition != "AgentRun" {
			continue
		}
		know, dropped := workspace.ParseKnowledgeSources(x.Value)
		var run struct {
			K []json.RawMessage `json:"knowledgeSources"`
		}
		_ = json.Unmarshal(x.Value, &run)
		if dropped != 0 || len(know) != len(run.K) {
			t.Errorf("a published run's knowledge sources are not all kept: %d of %d, %d dropped", len(know), len(run.K), dropped)
		}
		for _, k := range know {
			if k.Locator != nil {
				withLocator++
			}
		}
	}
	if withLocator == 0 {
		t.Fatal("no published knowledge source with a locator")
	}
}
