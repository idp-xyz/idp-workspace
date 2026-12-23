package transport

import (
	"errors"
	"fmt"
	"net/url"
	"testing"
)

// D104: the log gets the operation, the system's address and why. The path and the query of the address hold ids of runs and names of people: they are
// not in it, however the *url.Error is wrapped.
func TestTheCauseOfACallNamesTheAddressAndNotThePath(t *testing.T) {
	const at = "http://idp-host.internal:8450/v1/runs/ws_7f3a/events?after=9&owner=alice%40acme.example"
	refused := errors.New("dial tcp 10.0.0.9:8450: connect: connection refused")
	get := func(u string) error { return &url.Error{Op: "Get", URL: u, Err: refused} }
	_, unparsable := url.Parse("http://idp-host.internal:8450/%zz/v1/runs/ws_7f3a?owner=alice")
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"plain":                       {get(at), "Get http://idp-host.internal:8450: dial tcp 10.0.0.9:8450: connect: connection refused"},
		"wrapped":                     {fmt.Errorf("object store get: %w", get(at)), "object store get: Get http://idp-host.internal:8450: dial tcp 10.0.0.9:8450: connect: connection refused"},
		"kept back":                   {Hide("token endpoint unreachable", get(at)), "token endpoint unreachable: Get http://idp-host.internal:8450: dial tcp 10.0.0.9:8450: connect: connection refused"},
		"kept back, both wrapped":     {fmt.Errorf("x: %w", Hide("said", fmt.Errorf("y: %w", get(at)))), "x: said: y: Get http://idp-host.internal:8450: dial tcp 10.0.0.9:8450: connect: connection refused"},
		"two of them":                 {errors.Join(get("https://a.internal/v1/x?owner=alice"), get("https://b.internal/v1/runs/ws_7f3a")), "Get https://a.internal: " + refused.Error() + "\nGet https://b.internal: " + refused.Error()},
		"one in another":              {&url.Error{Op: "Get", URL: at, Err: get("https://b.internal/v1/runs/ws_7f3a")}, "Get http://idp-host.internal:8450: Get https://b.internal: " + refused.Error()},
		"an address that is no URL":   {unparsable, `parse http://idp-host.internal:8450: invalid URL escape "%zz"`},
		"a query and no path":         {get("http://[fd00::9]:8450?owner=alice"), "Get http://[fd00::9]:8450: " + refused.Error()},
		"a password in the address":   {get("http://ws:s3cret@idp-host.internal/v1/runs/ws_7f3a"), "Get http://idp-host.internal: " + refused.Error()},
		"no scheme":                   {get("idp-host:8450/v1/runs/ws_7f3a?next=http://alice"), "Get idp-host:8450: " + refused.Error()},
		"no address":                  {get("/v1/runs/ws_7f3a?owner=alice"), "Get (no address): " + refused.Error()},
		"what is no call is as it is": {Hide("the credential could not be read", errors.New("open /run/secrets/host/token: permission denied")), "the credential could not be read: open /run/secrets/host/token: permission denied"},
		"nothing":                     {nil, ""},
	} {
		if got := Cause(c.err); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
}
