// Package vaultsealtest builds vault master key rings for tests.
package vaultsealtest

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

// Ring is the one-key ring {legacy: raw} of a 32-byte master key, the ring
// every store opened its rows with before envelopes named their kid. A nil
// or short raw is a nil ring.
func Ring(raw []byte) *vaultkey.Ring {
	if len(raw) != 32 {
		return nil
	}
	ring, err := vaultkey.Single(vaultkey.LegacyKeyID, Encode(raw))
	if err != nil {
		panic(err)
	}
	return ring
}

// Keys is a ring of several raw keys by kid, active being one of them.
func Keys(active string, raw map[string][]byte) *vaultkey.Ring {
	encoded := make(map[string][]byte, len(raw))
	for kid, key := range raw {
		encoded[kid] = Encode(key)
	}
	ring, err := vaultkey.New(active, encoded)
	if err != nil {
		panic(err)
	}
	return ring
}

// Encode is the Fernet encoding of a 32-byte key.
func Encode(raw []byte) []byte {
	return []byte(base64.URLEncoding.EncodeToString(raw))
}

// Raw is a 32-byte key of one repeated byte.
func Raw(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// LegacyEnvelope is what a store wrote before envelopes named their key id:
// the bare AES-256-GCM output (random nonce) under label's key derived from
// raw, the legacy master key.
func LegacyEnvelope(raw []byte, label string, plaintext, aad []byte) []byte {
	key, err := hkdf.Key(sha256.New, raw, nil, label, 32)
	if err != nil {
		panic(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return aead.Seal(nil, nil, plaintext, aad)
}

// ForeignRing is a ring whose active key id is kid and which also holds
// legacy under raw: an envelope it seals names kid, which a ring of raw alone
// does not hold.
func ForeignRing(raw []byte, kid string) *vaultkey.Ring {
	return Keys(kid, map[string][]byte{vaultkey.LegacyKeyID: raw, kid: Raw(0x77)})
}
