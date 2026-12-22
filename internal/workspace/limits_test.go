package workspace

import (
	"encoding/json"
	"strings"
	"testing"
)

// T10 (ADR-0001 D83): the limits are characters, as the contract counts them, and a refusal does not repeat the value.
func TestManifestAndEntityLimitsAreCharacters(t *testing.T) {
	manifest := func(title, publisher string) error {
		return (&Manifest{SchemaVersion: ManifestSchemaVersion, Name: "orders", Version: "1.0.0", Title: title, Publisher: publisher,
			Actions: []ActionContract{{Name: "order.ask", Title: "Ask", Input: json.RawMessage(`{}`), Target: Target{Kind: TargetHostRun, Agent: "a"}}}}).Validate()
	}
	entity := func(id string) error { return ValidEntities([]Entity{{Type: "order", ID: id}}) }
	for name, c := range map[string]struct {
		limit int
		check func(string) error
	}{
		"title":     {200, func(s string) error { return manifest(s, "p") }},
		"publisher": {200, func(s string) error { return manifest("t", s) }},
		"entity id": {256, entity},
	} {
		if err := c.check(strings.Repeat("单", c.limit)); err != nil {
			t.Errorf("%s: %d characters: %v", name, c.limit, err)
		}
		if err := c.check(strings.Repeat("单", c.limit+1)); err == nil {
			t.Errorf("%s: %d characters were accepted", name, c.limit+1)
		} else if strings.Contains(err.Error(), "单") {
			t.Errorf("%s: the refusal repeats the value: %v", name, err)
		}
	}
}
