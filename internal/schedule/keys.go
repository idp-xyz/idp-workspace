// Package schedule lets a member's agents start on their own at the times the member set (ADR-0001 D129 to D132): the offline grant they run with, and the
// worker that registers what is due, starts it at idp-host, follows it and writes how it ended.
package schedule

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
)

// What is sealed, bound into the sealed value.
const (
	purposeToken    = "schedule-grant"
	purposeVerifier = "schedule-verifier"
)

// Keys seal the refresh tokens (D129). They are a key of their own, which can be replaced: the erasure key, from which the names of the erased are derived,
// cannot. What was sealed with the previous key still opens, and is sealed with the present one at its next refresh.
type Keys struct{ current, previous cipher.AEAD }

// NewKeys reads the present key and, when there is one, the key of before: 64 hexadecimal digits each.
func NewKeys(current, previous string) (*Keys, error) {
	if current == previous {
		return nil, errors.New("the grant key and the previous one are the same")
	}
	c, err := gcm(current)
	if err != nil {
		return nil, errors.New("the grant key must be 64 hexadecimal digits")
	}
	k := &Keys{current: c}
	if previous != "" {
		if k.previous, err = gcm(previous); err != nil {
			return nil, errors.New("the previous grant key must be 64 hexadecimal digits")
		}
	}
	return k, nil
}

func gcm(key string) (cipher.AEAD, error) {
	raw, err := hex.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("not 64 hexadecimal digits")
	}
	b, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// bound is the additional data of a sealed value: none of its parts can hold the NUL between them (an identifier, a constant, a stored text).
func bound(tenant, purpose, subject string) []byte {
	return []byte(tenant + "\x00" + purpose + "\x00" + subject)
}

func (k *Keys) seal(tenant, purpose, subject, plain string) ([]byte, error) {
	nonce := make([]byte, k.current.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.current.Seal(nonce, nonce, []byte(plain), bound(tenant, purpose, subject)), nil
}

// open says as well whether the key of before opened it.
func (k *Keys) open(tenant, purpose, subject string, sealed []byte) (plain string, old bool, err error) {
	for _, g := range []cipher.AEAD{k.current, k.previous} {
		if g == nil || len(sealed) < g.NonceSize() {
			continue
		}
		if b, err := g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], bound(tenant, purpose, subject)); err == nil {
			return string(b), g == k.previous, nil
		}
	}
	return "", false, errors.New("the sealed value does not open")
}
