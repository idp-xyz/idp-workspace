package schedule

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"idp-workspace/adapters/store/postgres"
	"idp-workspace/internal/transport"
)

// Settings are what the environment says of the scheduled runs.
type Settings struct {
	On     bool
	Keys   *Keys
	Client *Client
	TTL    time.Duration
	Limits postgres.ScheduleLimits
}

// DefaultClientID is the client of the offline grants at the identity provider.
const DefaultClientID = "idp-workspace-schedules"

// ReadSettings reads them. The switch is off without a word. On, everything the runs need has to be there: a service that took schedules and could not
// start one would fail its members where nobody looks. Off, what is there is still read, so that the erasure of a member can take back the grant they gave
// while it was on; nil when that is not possible. env gives a setting or its default, secret one that may be in a file; publicURL is this service's own
// address, and exchanges says that idp-host is called with an exchanged token.
func ReadSettings(env func(key, def string) string, secret func(key string) string, publicURL string, exchanges bool) (*Settings, error) {
	switch strings.ToLower(env("IDP_WORKSPACE_SCHEDULES", "off")) {
	case "on":
		s, err := readSettings(env, secret, publicURL, exchanges)
		if err != nil {
			return nil, err
		}
		s.On = true
		return s, nil
	case "off":
		s, err := readSettings(env, secret, publicURL, exchanges)
		if err != nil {
			return nil, nil //nolint:nilerr // off: what is missing is nobody's mistake
		}
		return s, nil
	}
	return nil, errors.New("IDP_WORKSPACE_SCHEDULES must be on or off")
}

func readSettings(env func(key, def string) string, secret func(key string) string, publicURL string, exchanges bool) (*Settings, error) {
	const on = "IDP_WORKSPACE_SCHEDULES=on needs "
	if !exchanges {
		return nil, errors.New(on + "targets.host in IDP_WORKSPACE_CONFIG with auth: exchange: a run is started with the member's own token, exchanged for idp-host")
	}
	if publicURL == "" {
		return nil, errors.New(on + "IDP_WORKSPACE_PUBLIC_URL: the identity provider sends the member's browser back to it")
	}
	key := secret("IDP_WORKSPACE_GRANT_KEY")
	if key == "" {
		return nil, errors.New(on + "IDP_WORKSPACE_GRANT_KEY or IDP_WORKSPACE_GRANT_KEY_FILE (64 hexadecimal digits), which seals the members' grants")
	}
	s := &Settings{Limits: postgres.DefaultScheduleLimits, TTL: DefaultGrantTTL}
	var err error
	if s.Keys, err = NewKeys(key, secret("IDP_WORKSPACE_GRANT_KEY_PREVIOUS")); err != nil {
		return nil, fmt.Errorf("IDP_WORKSPACE_GRANT_KEY: %w", err)
	}
	const secretKey = "IDP_WORKSPACE_GRANT_CLIENT_SECRET"
	if secret(secretKey) == "" {
		return nil, errors.New(on + secretKey + " or " + secretKey + "_FILE: the client " + DefaultClientID + " at the identity provider is a confidential one")
	}
	s.Client = &Client{ID: env("IDP_WORKSPACE_GRANT_CLIENT_ID", DefaultClientID), Scope: env("IDP_WORKSPACE_GRANT_SCOPE", "openid offline_access"), RedirectURL: strings.TrimRight(publicURL, "/") + CallbackPath,
		Secret: func() (string, error) { // read again every time: it may be replaced
			if v := secret(secretKey); v != "" {
				return v, nil
			}
			return "", transport.Hide("the credential could not be read", errors.New(secretKey+" is empty or its file cannot be read"))
		}}
	if !strings.Contains(" "+s.Client.Scope+" ", " offline_access ") {
		return nil, errors.New("IDP_WORKSPACE_GRANT_SCOPE must have offline_access: without it there is no grant that outlasts the member's session")
	}
	for _, x := range []struct {
		key string
		dst *string
	}{{"IDP_WORKSPACE_GRANT_AUTHORIZE_URL", &s.Client.AuthorizeURL}, {"IDP_WORKSPACE_GRANT_TOKEN_URL", &s.Client.TokenURL}, {"IDP_WORKSPACE_GRANT_REVOKE_URL", &s.Client.RevokeURL}} {
		if *x.dst = env(x.key, ""); *x.dst == "" {
			return nil, errors.New(on + x.key)
		}
		if u, err := url.Parse(*x.dst); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.Fragment != "" {
			return nil, errors.New(x.key + " must be an absolute http(s) address")
		}
	}
	if v := env("IDP_WORKSPACE_GRANT_TTL", ""); v != "" {
		if s.TTL, err = lifetime(v); err != nil || s.TTL < time.Hour || s.TTL > MaxGrantTTL {
			return nil, errors.New("IDP_WORKSPACE_GRANT_TTL must be between 1h and 365d, for example 90d")
		}
	}
	for _, x := range []struct {
		key string
		dst *int
	}{{"IDP_WORKSPACE_SCHEDULES_PER_MEMBER", &s.Limits.PerMember}, {"IDP_WORKSPACE_SCHEDULE_STARTS_PER_DAY", &s.Limits.StartsPerDay}, {"IDP_WORKSPACE_SCHEDULE_STARTS_PER_TENANT_DAY", &s.Limits.StartsPerTenantDay},
		{"IDP_WORKSPACE_SCHEDULE_ACTIVE_PER_MEMBER", &s.Limits.ActivePerMember}, {"IDP_WORKSPACE_SCHEDULE_ACTIVE_PER_TENANT", &s.Limits.ActivePerTenant}} {
		if v := env(x.key, ""); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return nil, errors.New(x.key + " must be a positive integer")
			}
			*x.dst = n
		}
	}
	return s, nil
}

// lifetime reads a duration in days ("90d") or as Go writes it ("2160h").
func lifetime(v string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 || n > 10000 {
			return 0, errors.New("not a number of days")
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(v)
}
