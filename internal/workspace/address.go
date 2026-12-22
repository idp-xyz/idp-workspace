package workspace

import (
	"regexp"
	"strings"
)

// addressWord stands where an address was: the word the shell uses.
const addressWord = "目标系统"

// The rule of what an address is (ADR-0001 D80). The shell has the same one (apps/web/src/errors.ts, withoutAddresses) and the tests of both read
// testdata/addresses.json. Only ASCII is named here: \s is not the same set in Go and in JavaScript.
var (
	// scheme:// and what is printable, up to a closing bracket, a quote or a ">"
	addressURL = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]{0,30}://[!#-&(*-=?-_a-~]+`)
	// an IPv6 address in brackets, with a port
	addressIPv6 = regexp.MustCompile(`\[[0-9A-Fa-f.]*:[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*(?:%[0-9A-Za-z._-]+)?\]:[0-9]{1,5}\b`)
	// an IPv4 address with a port
	addressIPv4 = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}:[0-9]{1,5}\b`)
	// what may be a host with a port; hostName decides
	addressHost = regexp.MustCompile(`[A-Za-z0-9_.-]{1,255}:[0-9]{2,5}\b`)
	hostLetter  = regexp.MustCompile(`[A-Za-z]`)
	timeStamp   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}$`) // the start of 2026-12-22T10:20
)

// NoAddress is s without the addresses in it: URLs, and hosts and IP addresses with a port. It is for the text of errors only, never for an answer, a
// title or the name of a file. Everything else stays as it is, white space too.
func NoAddress(s string) string {
	s = addressURL.ReplaceAllLiteralString(s, addressWord)
	s = addressIPv6.ReplaceAllLiteralString(s, addressWord)
	s = addressIPv4.ReplaceAllLiteralString(s, addressWord)
	return addressHost.ReplaceAllStringFunc(s, func(m string) string {
		if host := m[:strings.LastIndexByte(m, ':')]; hostName(host) {
			return addressWord
		}
		return m
	})
}

// hostName: a letter, and a dot or a hyphen, so that order:1001 and 12:30 are none; no underscore, which a tool's name has and a host's does not.
func hostName(s string) bool {
	return hostLetter.MatchString(s) && strings.ContainsAny(s, ".-") && !strings.Contains(s, "_") && !timeStamp.MatchString(s)
}
