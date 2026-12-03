package keys

import (
	"crypto/ed25519"
	"errors"
	"slices"
	"time"
)

// Signature is an Ed25519 signature with the id of the key that made it.
type Signature struct {
	KeyID string
	Bytes []byte
}

// Signer signs with the checkpoint, epoch link and reference signing key
// (ADR-0058 decision 7): checkpoints (E4.8a, E4.8b), epoch links (E0.7b)
// and references (E7.1a, E7.1b). One key, a key id on each signature, and
// the old public key stays published for verification. A KMS signer is a
// later implementation of this interface; this release ships the
// mounted-file signer only.
type Signer interface {
	// Sign signs message with the current key (the newest by created).
	// ErrKeyMissing: the key is missing or invalid, and the feature that
	// signs is off. The caller adds its own domain separation to message.
	Sign(message []byte) (Signature, error)
	// PublicKeys are the public keys of every key held (both during a
	// rotation), newest first, for publication and verification.
	PublicKeys() ([]PublicKey, error)
}

// fileSigner is the mounted-file Signer.
type fileSigner struct{ src *fileSource[PrivateKey] }

func (f *fileSigner) Sign(message []byte) (Signature, error) {
	keys, err := f.src.get()
	if err != nil {
		return Signature{}, err
	}
	k := keys[newest(keys, func(k PrivateKey) time.Time { return k.Created })]
	return Signature{KeyID: k.ID, Bytes: ed25519.Sign(k.Key, message)}, nil
}

func (f *fileSigner) PublicKeys() ([]PublicKey, error) {
	keys, err := f.src.get()
	if err != nil {
		return nil, err
	}
	out := make([]PublicKey, len(keys))
	for n, k := range keys {
		pub, _ := k.Key.Public().(ed25519.PublicKey)
		out[n] = PublicKey{ID: k.ID, Key: pub, Created: k.Created}
	}
	sortNewestFirst(out)
	return out, nil
}

func sortNewestFirst(keys []PublicKey) {
	slices.SortFunc(keys, func(a, b PublicKey) int { return b.Created.Compare(a.Created) })
}

// ErrUnknownKeyID reports a signature whose key id no held public key has.
var ErrUnknownKeyID = errors.New("security signal signature key id is not held")

// ErrBadSignature reports a signature that does not verify.
var ErrBadSignature = errors.New("security signal signature does not verify")

// Verify checks sig over message against the public key its key id names.
// Both keys of a rotation verify.
func Verify(keys []PublicKey, message []byte, sig Signature) error {
	for _, k := range keys {
		if k.ID != sig.KeyID {
			continue
		}
		if len(k.Key) != ed25519.PublicKeySize || !ed25519.Verify(k.Key, message, sig.Bytes) {
			return ErrBadSignature
		}
		return nil
	}
	return ErrUnknownKeyID
}
