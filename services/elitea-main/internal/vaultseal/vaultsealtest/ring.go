// Package vaultsealtest builds vault master key rings for tests.
package vaultsealtest

import (
	"bytes"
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
