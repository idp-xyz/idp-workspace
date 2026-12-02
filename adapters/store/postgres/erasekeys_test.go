package postgres

import (
	"bytes"
	"strings"
	"testing"
)

func TestKeysSealAndHMAC(t *testing.T) {
	if _, err := NewKeys([]byte("short")); err == nil {
		t.Fatal("a short master key was accepted")
	}
	k, err := NewKeys([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := k.Seal("tenant-a", "deletion-token", []byte("member-token"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("member-token")) {
		t.Fatal("the sealed value holds the plain text")
	}
	if plain, err := k.Open("tenant-a", "deletion-token", sealed); err != nil || string(plain) != "member-token" {
		t.Fatalf("%q %v", plain, err)
	}
	// bound to its tenant and its purpose: a value cannot be moved to another row kind or tenant
	if _, err := k.Open("tenant-b", "deletion-token", sealed); err == nil {
		t.Error("opened under another tenant")
	}
	if _, err := k.Open("tenant-a", "erasure-subject", sealed); err == nil {
		t.Error("opened for another purpose")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := k.Open("tenant-a", "deletion-token", sealed); err == nil {
		t.Error("opened a tampered value")
	}
	// the HMAC is per tenant and per label, and stable
	a := k.HMAC("tenant-a", "subject", "bob")
	if a != k.HMAC("tenant-a", "subject", "bob") || a == k.HMAC("tenant-b", "subject", "bob") || a == k.HMAC("tenant-a", "request", "bob") || len(a) != 64 {
		t.Errorf("hmac: %s", a)
	}
	k2, _ := NewKeys([]byte(strings.Repeat("j", 32)))
	if a == k2.HMAC("tenant-a", "subject", "bob") {
		t.Error("another key, the same HMAC")
	}
	if m := ErasedMarker("0a1b2c3d-0000-4000-8000-000000000001"); m != "erased-0a1b2c3d" {
		t.Errorf("%s", m)
	}
}
