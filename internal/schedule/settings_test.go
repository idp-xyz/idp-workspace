package schedule

import (
	"maps"
	"strings"
	"testing"
	"time"

	"idp-workspace/adapters/store/postgres"
)

// The switch is off without a word; on, the service does not start without what a run needs, and says what is missing.
func TestSettings(t *testing.T) {
	full := map[string]string{
		"IDP_WORKSPACE_SCHEDULES": "on", "IDP_WORKSPACE_GRANT_KEY": strings.Repeat("ab", 32), "IDP_WORKSPACE_GRANT_CLIENT_SECRET": "s3cret-of-the-client",
		"IDP_WORKSPACE_GRANT_AUTHORIZE_URL": "https://login.example/auth", "IDP_WORKSPACE_GRANT_TOKEN_URL": "http://keycloak:8080/token", "IDP_WORKSPACE_GRANT_REVOKE_URL": "http://keycloak:8080/revoke",
	}
	read := func(set map[string]string, publicURL string, exchanges bool) (*Settings, error) {
		get := func(key, def string) string {
			if v := set[key]; v != "" {
				return v
			}
			return def
		}
		return ReadSettings(get, func(key string) string { return get(key, "") }, publicURL, exchanges)
	}
	with := func(kv ...string) map[string]string {
		out := maps.Clone(full)
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}
	const public = "https://workspace.example/"
	for _, off := range []map[string]string{{}, {"IDP_WORKSPACE_SCHEDULES": "off"}, {"IDP_WORKSPACE_SCHEDULES": "OFF"}} {
		if s, err := read(off, "", false); s != nil || err != nil {
			t.Errorf("off: %v %v", s, err)
		}
	}
	if s, err := read(with("IDP_WORKSPACE_SCHEDULES", ""), public, true); err != nil || s == nil || s.On || s.Client == nil {
		t.Errorf("off, with everything there: %+v %v", s, err)
	}
	s, err := read(full, public, true)
	if err != nil || !s.On {
		t.Fatal(s, err)
	}
	if s.TTL != 90*24*time.Hour || s.Limits != postgres.DefaultScheduleLimits || s.Client.ID != "idp-workspace-schedules" || s.Client.Scope != "openid offline_access" ||
		s.Client.RedirectURL != "https://workspace.example/schedules/callback" {
		t.Errorf("the defaults: %+v %+v", s, s.Client)
	}
	if v, err := s.Client.Secret(); v != "s3cret-of-the-client" || err != nil {
		t.Errorf("the secret: %q %v", v, err)
	}
	s, err = read(with("IDP_WORKSPACE_GRANT_TTL", "30d", "IDP_WORKSPACE_SCHEDULES_PER_MEMBER", "3", "IDP_WORKSPACE_SCHEDULE_STARTS_PER_DAY", "4", "IDP_WORKSPACE_SCHEDULE_STARTS_PER_TENANT_DAY", "5",
		"IDP_WORKSPACE_SCHEDULE_ACTIVE_PER_MEMBER", "6", "IDP_WORKSPACE_SCHEDULE_ACTIVE_PER_TENANT", "7", "IDP_WORKSPACE_GRANT_KEY_PREVIOUS", strings.Repeat("cd", 32), "IDP_WORKSPACE_GRANT_CLIENT_ID", "other"), public, true)
	if err != nil || s.TTL != 30*24*time.Hour || s.Limits != (postgres.ScheduleLimits{PerMember: 3, StartsPerDay: 4, StartsPerTenantDay: 5, ActivePerMember: 6, ActivePerTenant: 7}) || s.Client.ID != "other" {
		t.Errorf("set: %+v %v", s, err)
	}
	for _, c := range []struct {
		name      string
		set       map[string]string
		publicURL string
		exchanges bool
		says      string
	}{
		{"another word", with("IDP_WORKSPACE_SCHEDULES", "yes"), public, true, "must be on or off"},
		{"idp-host is not called with an exchanged token", full, public, false, "auth: exchange"},
		{"no address of its own", full, "", true, "IDP_WORKSPACE_PUBLIC_URL"},
		{"no key", with("IDP_WORKSPACE_GRANT_KEY", ""), public, true, "needs IDP_WORKSPACE_GRANT_KEY or IDP_WORKSPACE_GRANT_KEY_FILE"},
		{"a short key", with("IDP_WORKSPACE_GRANT_KEY", "abcd"), public, true, "64 hexadecimal digits"},
		{"a short previous key", with("IDP_WORKSPACE_GRANT_KEY_PREVIOUS", "abcd"), public, true, "previous"},
		{"the previous key is the present one", with("IDP_WORKSPACE_GRANT_KEY_PREVIOUS", full["IDP_WORKSPACE_GRANT_KEY"]), public, true, "the same"},
		{"no secret of the client", with("IDP_WORKSPACE_GRANT_CLIENT_SECRET", ""), public, true, "needs IDP_WORKSPACE_GRANT_CLIENT_SECRET"},
		{"no authorization address", with("IDP_WORKSPACE_GRANT_AUTHORIZE_URL", ""), public, true, "needs IDP_WORKSPACE_GRANT_AUTHORIZE_URL"},
		{"no token address", with("IDP_WORKSPACE_GRANT_TOKEN_URL", ""), public, true, "needs IDP_WORKSPACE_GRANT_TOKEN_URL"},
		{"no revocation address", with("IDP_WORKSPACE_GRANT_REVOKE_URL", ""), public, true, "needs IDP_WORKSPACE_GRANT_REVOKE_URL"},
		{"an address that is none", with("IDP_WORKSPACE_GRANT_REVOKE_URL", "keycloak/revoke"), public, true, "absolute"},
		{"a scope without the grant", with("IDP_WORKSPACE_GRANT_SCOPE", "openid"), public, true, "offline_access"},
		{"too long", with("IDP_WORKSPACE_GRANT_TTL", "366d"), public, true, "IDP_WORKSPACE_GRANT_TTL"},
		{"no time at all", with("IDP_WORKSPACE_GRANT_TTL", "0d"), public, true, "IDP_WORKSPACE_GRANT_TTL"},
		{"a limit of nothing", with("IDP_WORKSPACE_SCHEDULE_STARTS_PER_DAY", "0"), public, true, "IDP_WORKSPACE_SCHEDULE_STARTS_PER_DAY"},
	} {
		s, err := read(c.set, c.publicURL, c.exchanges)
		if s != nil || err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", c.name, err)
		}
		if err != nil && (strings.Contains(err.Error(), full["IDP_WORKSPACE_GRANT_KEY"]) || strings.Contains(err.Error(), "s3cret")) {
			t.Errorf("%s: the reason holds a secret: %v", c.name, err)
		}
	}
}
