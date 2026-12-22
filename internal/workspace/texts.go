package workspace

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// What the database takes as text (ADR-0001 D92): no NUL and nothing that is not UTF-8. A text is checked before it gets there, so that the caller is
// told 422 and not 500.

// Storable says whether every one of the texts can be stored.
func Storable(texts ...string) bool {
	for _, s := range texts {
		if strings.ContainsRune(s, 0) || !utf8.ValidString(s) {
			return false
		}
	}
	return true
}

// nulInJSON is \u0000 behind an even number of backslashes: \\u0000 is a backslash and five characters.
var nulInJSON = regexp.MustCompile(`(?:^|[^\\])(?:\\\\)*\\u0000`)

// StorableJSON says whether no text in a valid JSON document, a key included, holds a NUL.
func StorableJSON(raw json.RawMessage) bool { return !nulInJSON.Match(raw) }

// ReplaceNULs is a valid JSON document with U+FFFD in the place of every NUL. For what is stored after something was done: it cannot be refused any more.
func ReplaceNULs(raw json.RawMessage) json.RawMessage {
	return escaped.ReplaceAllFunc(raw, func(m []byte) []byte {
		if string(m) == `\u0000` {
			return []byte(`\ufffd`)
		}
		return m
	})
}

// escaped takes the escapes of a JSON text one by one, so that the second backslash of \\u0000 begins none.
var escaped = regexp.MustCompile(`\\(?:u0000|.)`)

// Shorten is s cut to at most max characters; what is cut ends in an ellipsis.
func Shorten(s string, max int) string {
	if rs := []rune(s); len(rs) > max {
		return string(rs[:max-1]) + "…"
	}
	return s
}
