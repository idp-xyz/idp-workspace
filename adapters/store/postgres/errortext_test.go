package postgres

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"idp-workspace/adapters/blob"
	"idp-workspace/internal/workspace"
)

// Section 4 item 3 of the design (ADR-0001 D80): the reason a domain of an erasure failed is handed out by GET /api/v1/erasures. That of an object
// store that is down held its address and the object's key.
func TestTheReasonOfAnErasureNamesNoAddress(t *testing.T) {
	// an address nothing listens on. Not that of a server just closed: a fake started after it may be given the same port, and then what should
	// not be reached is
	down := struct{ URL string }{"http://127.0.0.1:1"}
	at, _ := url.Parse(down.URL)
	cause := (&blob.S3{Endpoint: at, Bucket: "files", Region: "us-east-1", AccessKey: "a", SecretKey: "s", HTTP: http.DefaultClient}).Delete(context.Background(), "tenant-1/object-1")
	if cause == nil || !strings.Contains(cause.Error(), down.URL) {
		t.Fatalf("the log must still say where: %v", cause)
	}
	if got := safeError(cause); got != "object store delete: unreachable" {
		t.Errorf("%q", got)
	}
	for in, want := range map[string]string{
		"object store delete: HTTP 403 AccessDenied":             "object store delete: HTTP 403 AccessDenied",
		"the subject is still in zz_leak.note(1)":                "the subject is still in zz_leak.note(1)",
		"dial tcp 10.0.0.9:9000: connect: connection refused":    "dial tcp 目标系统: connect: connection refused",
		"Delete \"http://s3.internal:9000/files/t/o\": EOF":      "Delete \"目标系统\": EOF",
		strings.Repeat("a", 159) + " http://s3.internal:9000/fi": strings.Repeat("a", 159),
	} {
		if got := strings.TrimSpace(safeError(errText(in))); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := safeError(errText(strings.Repeat("a", 159) + "字")); !utf8.ValidString(got) {
		t.Errorf("cut inside a character: %q", got)
	}
}

type errText string

func (e errText) Error() string { return string(e) }

// T10 (ADR-0001 D83): the limits of an item are characters, as the contract and the columns count them, and a refusal does not repeat the value.
func TestItemReferenceLimitsAreCharacters(t *testing.T) {
	for _, char := range []string{"a", "单", "🚢"} {
		at, over := strings.Repeat(char, 256), strings.Repeat(char, 257)
		item := func(external, ref, entity string) *ItemInput {
			return &ItemInput{ExternalRef: external, Kind: workspace.ItemTask, Title: "T", Ref: workspace.Ref{System: "external", Kind: "x", ID: ref}, Entities: []workspace.Entity{{Type: "order", ID: entity}}}
		}
		if err := item(at, at, at).validate(); err != nil {
			t.Errorf("256 of %s: %v", char, err)
		}
		for name, in := range map[string]*ItemInput{"externalRef": item(over, "1", "1"), "ref.id": item("1", over, "1"), "entity id": item("1", "1", over)} {
			err := in.validate()
			if err == nil {
				t.Errorf("%s: 257 of %s were accepted", name, char)
			} else if strings.Contains(err.Error(), strings.Repeat(char, 10)) || !strings.Contains(err.Error(), "256 characters") {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}
