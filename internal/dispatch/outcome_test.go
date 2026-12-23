package dispatch

import (
	"slices"
	"testing"
)

// D99: a refusal is an answer; only no answer, or a 5xx, is an outage of the target.
func TestAnOutcomeTellsARefusalFromAnOutage(t *testing.T) {
	for _, c := range []struct {
		what string
		f    *Failure
		want string
	}{
		{"it was done", nil, "succeeded"},
		{"no answer", failure("TARGET_UNAVAILABLE", 0, ""), "unavailable"},
		{"a 5xx", failure("TARGET_UNAVAILABLE", 503, ""), "unavailable"},
		{"an answer that cannot be read", failure("TARGET_UNAVAILABLE", 200, ""), "unavailable"},
		{"an app's 5xx", failure("TARGET_REJECTED", 500, ""), "unavailable"},
		{"an app's 4xx", failure("TARGET_REJECTED", 499, ""), "refused"},
		{"an app's redirect", failure("TARGET_REJECTED", 302, ""), "refused"},
		{"what the workspace cannot forward", failure("TARGET_UNSUPPORTED", 0, ""), "refused"},
		{"an input that names no execution", failure("INVALID_INPUT", 0, ""), "refused"},
	} {
		if got := c.f.Outcome(); got != c.want || !slices.Contains(Outcomes, got) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}
