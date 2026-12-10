// Package vaultseal is the one place elitea-main derives a store key from the
// vault master key ring, and the versioned envelope every such store writes
// (issue 2957).
//
// Eight stores seal their rows with AES-256-GCM under a key derived by
// HKDF-SHA256 from the vault master key: MCP OAuth clients and tokens,
// provider OAuth grants and consent states, Microsoft app secrets and sign-in
// records, Entra sign-in assertions and delegations, governed MCP
// authorization references and the MCP response cursor. Before this package
// they derived from one key and recorded nothing about it, so the key could
// never change while their rows existed.
//
// An envelope now names the key id (kid) of the ring key it was sealed under:
//
//	magic (6 bytes) | kid length (1 byte, 1..32) | kid | AES-GCM output
//
// AES-GCM output is the random 12-byte nonce, the ciphertext and the tag, the
// bytes every store wrote before. An envelope without the magic is one of
// those older rows and opens under the kid legacy (vaultkey.LegacyKeyID),
// whose key every one of them was sealed with. New envelopes are sealed under
// the ring's active kid; under legacy they are written in that bare form, so
// an earlier release (a rolling upgrade, a rollback) still opens every value
// written while legacy is active, and moving back to legacy is a rotation
// like any other. The additional data a store binds is unchanged, so
// an envelope re-sealed under another kid opens with the same row.
//
// A random nonce starts with the magic with probability 2^-48. Open covers
// that case: an envelope whose header does not open is tried once more as an
// older envelope under legacy before it is refused.
//
// No error of this package carries key material or plaintext. Errors name
// the kid.
package vaultseal

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

// Magic starts every envelope that names its kid.
var Magic = []byte{0xee, 'v', 'k', 'i', 'd', '1'}

const (
	derivedKeyBytes = 32
	maxKeyIDBytes   = 32
	headerFixed     = 6 + 1
)

// ErrOpen means an envelope did not open: the bytes, the additional data or
// the key do not match. It never says which.
var ErrOpen = errors.New("vaultseal: the sealed value does not open")

// DeriveKey is the HKDF-SHA256 derivation of one store key from one 32-byte
// master key under label. It is the only HKDF call over the vault master key
// in elitea-main (TestEveryMasterKeyDerivationGoesThroughVaultseal). The
// caller clears the returned bytes.
func DeriveKey(root []byte, label string) ([]byte, error) {
	if len(root) != 32 {
		return nil, errors.New("vaultseal: a 32-byte master key is required")
	}
	if label == "" {
		return nil, errors.New("vaultseal: a derivation label is required")
	}
	return hkdf.Key(sha256.New, root, nil, label, derivedKeyBytes)
}

// DeriveKeys derives label's key from every kid of ring. The caller clears
// every returned key.
func DeriveKeys(ring *vaultkey.Ring, label string) (map[string][]byte, error) {
	if ring == nil {
		return nil, errors.New("vaultseal: the vault master key ring is required")
	}
	out := make(map[string][]byte, len(ring.KeyIDs()))
	for _, kid := range ring.KeyIDs() {
		root, err := ring.Raw(kid)
		if err != nil {
			clearAll(out)
			return nil, err
		}
		key, err := DeriveKey(root, label)
		clear(root)
		if err != nil {
			clearAll(out)
			return nil, fmt.Errorf("vaultseal: derive the %q key of key id %q: %w", label, kid, err)
		}
		out[kid] = key
	}
	return out, nil
}

// Sealer seals under the ring's active kid and opens under the kid an
// envelope names. It holds one AES-GCM cipher per kid of the ring it was
// built from and no copy of a master key. It is safe for concurrent use.
type Sealer struct {
	label  string
	active string
	aeads  map[string]cipher.AEAD
}

// New builds the sealer of label over ring. The ring may be destroyed
// afterwards.
func New(ring *vaultkey.Ring, label string) (*Sealer, error) {
	keys, err := DeriveKeys(ring, label)
	if err != nil {
		return nil, err
	}
	defer clearAll(keys)
	s := &Sealer{label: label, active: ring.Active(), aeads: make(map[string]cipher.AEAD, len(keys))}
	for kid, key := range keys {
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return nil, err
		}
		s.aeads[kid] = aead
	}
	if _, ok := s.aeads[s.active]; !ok {
		return nil, &vaultkey.UnknownKeyIDError{KeyID: s.active}
	}
	return s, nil
}

// Label is the derivation label.
func (s *Sealer) Label() string { return s.label }

// ActiveKeyID is the kid new envelopes are sealed under.
func (s *Sealer) ActiveKeyID() string { return s.active }

// Seal seals plaintext with aad under the active kid.
func (s *Sealer) Seal(plaintext, aad []byte) []byte {
	return sealUnder(s.active, s.aeads[s.active], plaintext, aad)
}

func sealUnder(kid string, aead cipher.AEAD, plaintext, aad []byte) []byte {
	if kid == vaultkey.LegacyKeyID {
		// The bare form every earlier release reads: a rolling upgrade, a
		// rollback, or a replica not yet updated opens what this one writes
		// while the active kid is legacy.
		return aead.Seal(nil, nil, plaintext, aad)
	}
	out := make([]byte, 0, headerFixed+len(kid)+aead.NonceSize()+len(plaintext)+aead.Overhead())
	out = append(out, Magic...)
	out = append(out, byte(len(kid)))
	out = append(out, kid...)
	return aead.Seal(out, nil, plaintext, aad)
}

// Open opens an envelope sealed with aad. An envelope without a kid opens
// under legacy. An envelope whose kid the sealer does not hold is a
// *vaultkey.UnknownKeyIDError naming the kid; any other failure is ErrOpen.
// The caller clears the returned plaintext.
func (s *Sealer) Open(envelope, aad []byte) ([]byte, error) {
	kid, body, versioned := Split(envelope)
	if !versioned {
		return s.openUnder(vaultkey.LegacyKeyID, envelope, aad)
	}
	plaintext, err := s.openUnder(kid, body, aad)
	if err == nil {
		return plaintext, nil
	}
	// A nonce that happened to start with the magic: an older envelope.
	if legacy, legacyErr := s.openUnder(vaultkey.LegacyKeyID, envelope, aad); legacyErr == nil {
		return legacy, nil
	}
	return nil, err
}

func (s *Sealer) openUnder(kid string, body, aad []byte) ([]byte, error) {
	aead, ok := s.aeads[kid]
	if !ok {
		return nil, &vaultkey.UnknownKeyIDError{KeyID: kid}
	}
	plaintext, err := aead.Open(nil, nil, body, aad)
	if err != nil {
		return nil, ErrOpen
	}
	return plaintext, nil
}

// Reseal answers envelope sealed under the active kid. An envelope already
// on the active kid is returned as it is, with changed false.
func (s *Sealer) Reseal(envelope, aad []byte) (resealed []byte, changed bool, err error) {
	if KeyID(envelope) == s.active {
		if _, err := s.Open(envelope, aad); err != nil {
			return nil, false, err
		}
		return envelope, false, nil
	}
	plaintext, err := s.Open(envelope, aad)
	if err != nil {
		return nil, false, err
	}
	defer clear(plaintext)
	return s.Seal(plaintext, aad), true, nil
}

// KeyID is the kid an envelope names: legacy for one written before
// envelopes named their kid.
func KeyID(envelope []byte) string {
	kid, _, versioned := Split(envelope)
	if !versioned {
		return vaultkey.LegacyKeyID
	}
	return kid
}

// Split answers an envelope's kid and AES-GCM body, and whether it carries a
// kid header at all.
func Split(envelope []byte) (kid string, body []byte, versioned bool) {
	if len(envelope) <= headerFixed || !bytes.HasPrefix(envelope, Magic) {
		return "", envelope, false
	}
	n := int(envelope[len(Magic)])
	if n < 1 || n > maxKeyIDBytes || len(envelope) < headerFixed+n {
		return "", envelope, false
	}
	kid = string(envelope[headerFixed : headerFixed+n])
	if !vaultkey.ValidKeyID(kid) {
		return "", envelope, false
	}
	return kid, envelope[headerFixed+n:], true
}

// KeyIDSQL is the SQL expression of the kid of the bytea column col, the
// same rule as KeyID: an envelope without the header is legacy. It is for
// the census and the re-seal selection, which must not read rows into Go to
// learn their kid. col must be a trusted column name.
func KeyIDSQL(col string) string {
	return fmt.Sprintf(`(CASE WHEN octet_length(%[1]s) > %[2]d AND substring(%[1]s FROM 1 FOR %[3]d) = '\x%[4]x'::bytea
      AND get_byte(%[1]s, %[3]d) BETWEEN 1 AND %[5]d AND octet_length(%[1]s) >= %[2]d + get_byte(%[1]s, %[3]d)
  THEN encode(substring(%[1]s FROM %[2]d + 1 FOR get_byte(%[1]s, %[3]d)), 'escape') ELSE '%[6]s' END)`,
		col, headerFixed, len(Magic), Magic, maxKeyIDBytes, vaultkey.LegacyKeyID)
}

func clearAll(keys map[string][]byte) {
	for kid, key := range keys {
		clear(key)
		delete(keys, kid)
	}
}

// Refusal is the error a store returns for an envelope that did not open:
// its own sentinel, which callers compare against, and, when the envelope
// names a key id the ring does not hold, that typed error beside it, so the
// operator can tell a missing ring key from a corrupt row.
func Refusal(sentinel, err error) error {
	var unknown *vaultkey.UnknownKeyIDError
	if errors.As(err, &unknown) {
		return fmt.Errorf("%w: %w", sentinel, unknown)
	}
	return sentinel
}
