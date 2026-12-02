package workspace_test

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
)

// tests/vectors/kb-uri-vectors.json is the list of file paths and the uris the Workspace's pages write for them (apps/web/src/knowledge.ts, kbUri).
// idp-cmi writes the uri of a zip entry with url.PathEscape per segment; this checks the list against that very function, so the TypeScript
// side is held to Go's semantics and not to our idea of them. (A path that is not in NFC needs golang.org/x/text/unicode/norm, which this
// module does not import: its expected uri is the one of the NFC form, and it is checked here only as far as the NFC form goes.)
func TestKnowledgeURIVectorsAreWhatGoPathEscapeWrites(t *testing.T) {
	raw, err := os.ReadFile("../../tests/vectors/kb-uri-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Vectors []struct {
			Name          string `json:"name"`
			Path          string `json:"path"`
			URI           string `json:"uri"`
			Refused       bool   `json:"refused"`
			InputIsNotNFC bool   `json:"inputIsNotNFC"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, v := range f.Vectors {
		if v.Refused {
			continue
		}
		path := v.Path
		if v.InputIsNotNFC {
			// the expected uri is the NFC form's: rebuild it from the expected uri, whose segments decode to the NFC path
			rest := strings.TrimPrefix(v.URI, "kb://me/")
			var segs []string
			for _, s := range strings.Split(rest, "/") {
				d, err := url.PathUnescape(s)
				if err != nil {
					t.Fatalf("%s: %v", v.Name, err)
				}
				segs = append(segs, d)
			}
			path = strings.Join(segs, "/")
		}
		var enc []string
		for _, s := range strings.Split(path, "/") {
			enc = append(enc, url.PathEscape(s))
		}
		if got := "kb://me/" + strings.Join(enc, "/"); got != v.URI {
			t.Errorf("%s: url.PathEscape writes %s, the vector says %s", v.Name, got, v.URI)
		}
		checked++
	}
	if checked < 20 {
		t.Fatalf("only %d vectors were checked", checked)
	}
}
