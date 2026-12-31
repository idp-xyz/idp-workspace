package schedule

import (
	"strings"
	"testing"
)

const (
	keyA = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	keyB = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
)

// T2 (D129): what is sealed opens only for the tenant, the member and the purpose it was sealed for.
func TestASealedGrantOpensOnlyWhereItBelongs(t *testing.T) {
	k, err := NewKeys(keyA, "")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := k.seal("tenant-a", purposeToken, "bob", "offline-token")
	if err != nil || strings.Contains(string(sealed), "offline-token") {
		t.Fatalf("sealed: %q, %v", sealed, err)
	}
	if plain, old, err := k.open("tenant-a", purposeToken, "bob", sealed); err != nil || plain != "offline-token" || old {
		t.Fatalf("opened: %q %v %v", plain, old, err)
	}
	for name, c := range map[string][3]string{"another member": {"tenant-a", purposeToken, "carol"}, "another tenant": {"tenant-b", purposeToken, "bob"}, "another purpose": {"tenant-a", purposeVerifier, "bob"},
		"the parts shifted": {"tenant-a\x00" + purposeToken, "", "bob"}} {
		if plain, _, err := k.open(c[0], c[1], c[2], sealed); err == nil {
			t.Errorf("%s opens it: %q", name, plain)
		}
	}
	if _, _, err := k.open("tenant-a", purposeToken, "bob", sealed[:5]); err == nil {
		t.Error("a piece opens")
	}
	twice, _ := k.seal("tenant-a", purposeToken, "bob", "offline-token")
	if string(twice) == string(sealed) {
		t.Error("the same token is sealed the same twice")
	}
}

func TestTheKeyCanBeReplaced(t *testing.T) {
	before, _ := NewKeys(keyA, "")
	sealed, _ := before.seal("t", purposeToken, "bob", "x")
	after, err := NewKeys(keyB, keyA)
	if err != nil {
		t.Fatal(err)
	}
	if plain, old, err := after.open("t", purposeToken, "bob", sealed); err != nil || plain != "x" || !old {
		t.Fatalf("with the key of before: %q old=%v %v", plain, old, err)
	}
	again, _ := after.seal("t", purposeToken, "bob", "x")
	if _, _, err := before.open("t", purposeToken, "bob", again); err == nil {
		t.Error("what is sealed now is sealed with the key of before")
	}
	if gone, _ := NewKeys(keyB, ""); gone != nil {
		if _, _, err := gone.open("t", purposeToken, "bob", sealed); err == nil {
			t.Error("it opens without the key it was sealed with")
		}
	}
}

func TestAGrantKeyIsRefused(t *testing.T) {
	for name, c := range map[string][2]string{"none": {"", ""}, "short": {keyA[:62], ""}, "long": {keyA + "00", ""}, "not hexadecimal": {strings.Repeat("zz", 32), ""}, "a previous one that is short": {keyA, "00"}, "the same twice": {keyA, keyA}} {
		if _, err := NewKeys(c[0], c[1]); err == nil {
			t.Errorf("%s: taken", name)
		} else if strings.Contains(err.Error(), keyA[:20]) {
			t.Errorf("%s: the message holds the key: %v", name, err)
		}
	}
}
