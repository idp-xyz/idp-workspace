package postgres

import (
	"strings"
	"testing"

	"idp-workspace/internal/workspace"
)

// F1: the limits of a title and a summary are characters, as the columns' CHECKs (length()) and the contract (maxLength) count them.
func TestItemLimitsAreCharacters(t *testing.T) {
	for _, c := range []struct {
		title, summary int
		ok             bool
	}{{300, 4000, true}, {301, 0, false}, {1, 4001, false}} {
		for _, char := range []string{"a", "单", "🚢"} {
			in := ItemInput{ExternalRef: "run:1", Kind: workspace.ItemRun, Title: strings.Repeat(char, c.title), Summary: strings.Repeat(char, c.summary), Ref: workspace.Ref{System: "host", Kind: "run", ID: "1"}}
			if err := in.validate(); (err == nil) != c.ok {
				t.Errorf("%d and %d of %s: %v", c.title, c.summary, char, err)
			}
		}
	}
}
