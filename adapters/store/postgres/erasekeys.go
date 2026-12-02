package postgres

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// Keys derives what the erasure machinery needs from one master key (IDP_WORKSPACE_ERASURE_KEY): the tenant's HMAC key (a subject
// is kept as an HMAC under it) and the sealing key of what is held for a while (a member's credential for idp-host, the subject of
// an erasure that is not verified yet). A nil Keys is "not configured": nothing is sealed and no erasure can be requested.
type Keys struct{ master []byte }

// NewKeys wraps a master key of at least 32 bytes.
func NewKeys(master []byte) (*Keys, error) {
	if len(master) < 32 {
		return nil, errors.New("the erasure key must be at least 32 bytes")
	}
	return &Keys{master: append([]byte(nil), master...)}, nil
}

func hexSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (k *Keys) derive(label string) []byte {
	m := hmac.New(sha256.New, k.master)
	m.Write([]byte(label))
	return m.Sum(nil)
}

// HMAC is the keyed name of value under the tenant's key and a label (subject, request).
func (k *Keys) HMAC(tenant, label, value string) string {
	m := hmac.New(sha256.New, k.derive("tenant\x00"+tenant))
	m.Write([]byte(label + "\x00" + value))
	return hex.EncodeToString(m.Sum(nil))
}

func (k *Keys) aead() (cipher.AEAD, error) {
	b, err := aes.NewCipher(k.derive("seal"))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Seal encrypts plain; the tenant and a purpose are bound as additional data, so a sealed value cannot be moved to another row kind.
func (k *Keys) Seal(tenant, purpose string, plain []byte) ([]byte, error) {
	g, err := k.aead()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, plain, []byte(tenant+"\x00"+purpose)), nil
}

// Open decrypts what Seal made.
func (k *Keys) Open(tenant, purpose string, sealed []byte) ([]byte, error) {
	g, err := k.aead()
	if err != nil {
		return nil, err
	}
	if len(sealed) < g.NonceSize() {
		return nil, errors.New("sealed value too short")
	}
	return g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], []byte(tenant+"\x00"+purpose))
}
