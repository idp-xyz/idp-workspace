package workspace

import (
	"encoding/json"
	"os"
	"testing"
)

// T6, T7: what is an address and what is not. The shell's test (apps/web/test/addresses.test.ts) reads the same file: a rule changed on one side only
// is red on that side.
func TestNoAddressIsTheRuleInTheFile(t *testing.T) {
	raw, err := os.ReadFile("testdata/addresses.json")
	if err != nil {
		t.Fatal(err)
	}
	type Words struct{ Name, In, Out string }
	var cases []struct {
		Words
		Strict []Words // the cases of the strict rule, which only the server has
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) < 20 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		if got := NoAddress(c.In); got != c.Out {
			t.Errorf("%s:\n%q\n%q, want\n%q", c.Name, c.In, got, c.Out)
		}
		if got := NoAddress(NoAddress(c.In)); got != NoAddress(c.In) {
			t.Errorf("%s: a second time it is %q", c.Name, got)
		}
	}
	strict := cases[len(cases)-1].Strict
	if len(strict) < 20 {
		t.Fatalf("%d cases of the strict rule", len(strict))
	}
	for _, c := range strict {
		if got := Relayed(c.In, 500); got != c.Out {
			t.Errorf("strict, %s:\n%q\n%q, want\n%q", c.Name, c.In, got, c.Out)
		}
		if got := Relayed(Relayed(c.In, 500), 500); got != Relayed(c.In, 500) {
			t.Errorf("strict, %s: a second time it is %q", c.Name, got)
		}
	}
}
