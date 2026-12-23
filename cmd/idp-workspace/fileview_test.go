package main

import "testing"

// ADR-0001 D40, D101: two switches, both off by default; the second needs the first.
func TestTheSwitchesOfTheViewTickets(t *testing.T) {
	for _, c := range []struct {
		view, earlier         string // "" = not set
		wantView, wantEarlier bool
		bad                   bool
	}{
		{"", "", false, false, false},
		{"on", "", true, false, false}, // what a deployment of before has: nothing changes for its idp-host
		{"ON", "off", true, false, false},
		{"on", "On", true, true, false},
		{"off", "on", false, false, true},
		{"", "on", false, false, true},
		{"on", "yes", false, false, true},
		{"yes", "", false, false, true},
	} {
		env := map[string]string{"IDP_WORKSPACE_FILE_VIEW": c.view, "IDP_WORKSPACE_FILE_VIEW_EARLIER": c.earlier}
		view, earlier, err := fileViews(func(key, def string) string {
			if v := env[key]; v != "" {
				return v
			}
			return def
		})
		if (err != nil) != c.bad || view != c.wantView || earlier != c.wantEarlier {
			t.Errorf("%q %q: %v %v %v", c.view, c.earlier, view, earlier, err)
		}
	}
}
