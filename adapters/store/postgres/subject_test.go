package postgres

import (
	"strings"
	"testing"
)

// The rule for the subject of an erasure, the same vectors in all four components.
func TestValidSubjectVectors(t *testing.T) {
	refused := []string{"", "  ", "  ", "(none)", "[erased]", "erased-1", "Erased-1", "DELETED-x", "deleted-", "a\x00b", "a\nb", "a\u0085b", "a\x7fb", "\xff", strings.Repeat("é", 513)}
	for _, s := range refused {
		if err := ValidSubject(s); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
	accepted := []string{strings.Repeat("é", 512), "erased", "alice-erased-1", "ops", "0a1b2c3d-0000-4000-8000-000000000001", "1001", "(none) of them", "x [erased]"}
	for _, s := range accepted {
		if err := ValidSubject(s); err != nil {
			t.Errorf("%q was refused: %v", s[:min(len(s), 20)], err)
		}
	}
}
