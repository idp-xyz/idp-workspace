package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"idp-workspace/internal/workspace"
)

// eerAck is what the fake idp-eer answers to an approval (TestEERDecision and TestEERDecisionContract).
func eerAck(decision string) string {
	return fmt.Sprintf(`{"tenant_id":"eer-t","execution_id":"execution:9","decision":%q,"accepted":true}`, decision)
}

// eerSchema is one of the copies in testdata/eer-v1: compiled, and the two members the test reads by name.
type eerSchema struct {
	compiled   *jsonschema.Schema
	Required   []string                   `json:"required"`
	Properties map[string]json.RawMessage `json:"properties"`
}

func (s eerSchema) validate(t *testing.T, what string, raw []byte) {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("%s is not JSON: %v (%s)", what, err, raw)
	}
	if err := s.compiled.Validate(v); err != nil {
		t.Errorf("%s does not follow idp-eer's schema: %v\n%s", what, err, raw)
	}
}

// eerSchemas compiles the request and the acknowledgement. The three documents are registered by their $id, so the
// $ref to tenant-id resolves to the copy; the compiler has no loader for https, so nothing comes from the network.
func eerSchemas(t *testing.T) (request, ack eerSchema) {
	t.Helper()
	c := jsonschema.NewCompiler()
	load := func(name string) (string, []byte) {
		raw, err := os.ReadFile("testdata/eer-v1/" + name + ".schema.json")
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		m, _ := doc.(map[string]any)
		id, _ := m["$id"].(string)
		if err := c.AddResource(id, doc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return id, raw
	}
	load("tenant-id")
	requestID, requestRaw := load("execution-approval-request")
	ackID, ackRaw := load("execution-approval-ack")
	build := func(id string, raw []byte) (s eerSchema) {
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		var err error
		if s.compiled, err = c.Compile(id); err != nil {
			t.Fatal(err)
		}
		return s
	}
	return build(requestID, requestRaw), build(ackID, ackRaw)
}

// TestEERDecisionContract holds the one operation of eer/v1 the workspace calls (ADR-0001 D86) to idp-eer's own
// schemas: the bytes the dispatcher sends follow the request's, the fake's answer follows the acknowledgement's, and
// what the dispatcher reads of the answer is required there. testdata/eer-v1 is a byte-for-byte copy of idp-eer's
// contracts/schemas/eer/v1; the platform's tools/platform.py check compares the two (GOLDEN_PAIRS).
func TestEERDecisionContract(t *testing.T) {
	request, ack := eerSchemas(t)
	for action, decision := range map[string]string{"approve": "approved", "reject": "rejected"} {
		t.Run(action, func(t *testing.T) {
			var got seen
			answer := eerAck(decision)
			srv := fake(t, 202, answer, &got)
			d := &Dispatcher{EER: &Downstream{Endpoint: srv.URL, Auth: AuthForward}, EERTenant: "eer-t"}
			r := req(workspace.Target{Kind: workspace.TargetEERDecision, Decision: action}, `{}`)
			r.Item = &workspace.InboxItem{ID: "i1", Ref: workspace.Ref{System: "eer", Kind: "execution", ID: "execution:9"}}
			res, f := d.Dispatch(context.Background(), r)
			if f != nil {
				t.Fatal(f)
			}
			request.validate(t, "the request", got.raw)
			ack.validate(t, "the fake's answer", []byte(answer))
			for field := range got.body {
				if _, ok := request.Properties[field]; !ok {
					t.Errorf("the workspace sends %s, which idp-eer's request does not have", field)
				}
			}
			if got.body["decision"] != decision {
				t.Errorf("%s was sent as %v", action, got.body["decision"])
			}
			var out struct {
				Decision string `json:"decision"`
				Accepted bool   `json:"accepted"`
			}
			if err := json.Unmarshal(res, &out); err != nil || out.Decision != decision || !out.Accepted {
				t.Errorf("the answer was read as %s (%v)", res, err)
			}
		})
	}
	// the two fields eerDecision reads of the answer
	for _, field := range []string{"decision", "accepted"} {
		if !slices.Contains(ack.Required, field) {
			t.Errorf("the workspace reads %s, which idp-eer's acknowledgement does not require: %v", field, ack.Required)
		}
	}
}
