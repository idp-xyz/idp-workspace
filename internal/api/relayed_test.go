package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"idp-workspace/internal/transport"
)

// ADR-0001 D94: the words of another system's refusal reach the caller without addresses and tokens, and with everything the caller named.
func TestARelayedRefusalKeepsItsWordsAndLosesItsAddresses(t *testing.T) {
	said := func(code, message string) *transport.Problem {
		t.Helper()
		answer, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message}})
		var pb *transport.Problem
		if !errors.As(systemProblem("idp-cmi", 422, answer), &pb) {
			t.Fatal("no problem")
		}
		return pb
	}
	for _, real := range []string{
		"uri kb://x/y names knowledge base a, not b", "document d1 is at revision 3, not 2", "run is RUNNING, not awaiting input", "gateway main is not configured on this host",
	} {
		if pb := said("INVALID", real); pb.Message != real || pb.Code != "INVALID" {
			t.Errorf("%q became %q", real, pb.Message)
		}
	}
	const gone = "（地址已隐去）"
	for name, c := range map[string]struct{ in, want string }{
		"an address put together by the cleaning": {"at http:/\u200b/idp-cmi:8095/v1 and db.\u200binternal:54\u206032", "at " + gone + " and " + gone},
		"a token put together by the cleaning":    {"Bea\u200brer abcdefghij0123456789", "Bearer （凭据已隐去）"},
		"an address across the cut":               {strings.Repeat("a", 480) + " postgres://ws:secret@db.internal/ws", strings.Repeat("a", 480) + " " + gone},
		"a host across the cut":                   {strings.Repeat("a", 485) + " db.internal.example:5432", strings.Repeat("a", 485) + " " + gone},
		"long":                                    {strings.Repeat("单", 501), strings.Repeat("单", 499) + "…"},
		"nothing but what is cleaned away":        {"\u200b\u2060", "idp-cmi refused the request"},
	} {
		if pb := said("INVALID", c.in); pb.Message != c.want {
			t.Errorf("%s: %q, want %q", name, pb.Message, c.want)
		}
	}
	for code, want := range map[string]string{"surface.set_invalid": "surface.set_invalid", "eyJhbGciOiJub25l.eyJzdWIiOiJib2Ii.c2ln": "HTTP_422", "CONFLICT\n": "HTTP_422"} {
		if pb := said(code, "m"); pb.Code != want {
			t.Errorf("%q: %q", code, pb.Code)
		}
	}
}
