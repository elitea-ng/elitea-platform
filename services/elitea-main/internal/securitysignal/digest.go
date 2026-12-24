package securitysignal

// Keyed digests of the signal ledger (ADR-0058 decisions 1 and 7, story
// E0.3).
//
// Every stable tag of a person or an artifact that the ledger chains or
// exports — signal.dedup_key, signal.provenance.digest, the
// signal.evidence digest and the client key digest — is an HMAC-SHA256 with
// the deployment key, written "<key id>:<64 lower-case hex>". The key id
// prefix makes a rotation visible: a value made with a retired key is told
// apart, and correlation and coalescing do not join across the rotation
// (ADR-0058 "Key custody"). Without the key a value cannot be reproduced, so
// a tag of a person cannot be reversed by trying user ids.
//
// Inputs are length-prefixed, so no choice of field values can shift a field
// boundary, and each purpose has its own domain label, so a dedup key and a
// content digest never collide even over the same bytes.
//
// The key itself comes through KeySource. It is never in the database or in
// the chart values; the Secret, its mount and its bootstrap are E0.14.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"hash"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxDigestKeys is how many deployment keys a source may hold: the
	// current key and the one being retired (or introduced).
	MaxDigestKeys = 2
	// MinDigestSecretBytes is the shortest accepted deployment key.
	MinDigestSecretBytes = 32
)

// Domain labels: one per purpose.
const (
	dedupLabel  = "elitea.security_signal.dedup.v1"
	digestLabel = "elitea.security_signal.digest.v1"
	// windowSubjectLabel keys the coalescing window of a type whose registry
	// key is KeySubject (E0.5a).
	windowSubjectLabel = "elitea.security_signal.window.subject.v1"
)

// Purposes of a digest under the digest label.
const (
	purposeContent   = "content"
	purposeClientKey = "client_key"
)

// A key id is at most 32 characters, so "<key id>:<64 hex>" stays within the
// 128 characters the elitea.audit.v1 schema allows for dedup_key and every
// digest.
var (
	digestKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	keyedValuePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}:[0-9a-f]{64}$`)
)

// DigestKey is one deployment HMAC key.
type DigestKey struct {
	ID      string
	Secret  []byte
	Created time.Time
}

// KeySource gives the current deployment keys. It is called for every
// digest, so a rotated key is picked up without a restart. E0.14 provides
// the production source (a mounted Secret).
type KeySource interface {
	DigestKeys() ([]DigestKey, error)
}

// ErrNoDigestKey reports a key source with no usable key. A caller must not
// write a signal without its digests (E0.14 defines the missing-key
// behaviour).
var ErrNoDigestKey = errors.New("security signal digest key is not available")

// ErrUnknownDigestKey reports a keyed value whose key id the source does
// not hold.
var ErrUnknownDigestKey = errors.New("security signal digest key id is not held")

// ValidateDigestKeys checks a key set: one or two keys, each id in the key
// id grammar and distinct, each secret at least MinDigestSecretBytes, and
// two keys with different created times so the newest is not ambiguous.
// Errors name the key id, never the secret.
func ValidateDigestKeys(keys []DigestKey) error {
	if len(keys) == 0 || len(keys) > MaxDigestKeys {
		return fmt.Errorf("%w: a key source must hold 1 to %d keys", ErrNoDigestKey, MaxDigestKeys)
	}
	seen := map[string]bool{}
	for i, k := range keys {
		if !digestKeyIDPattern.MatchString(k.ID) {
			return fmt.Errorf("%w: key %d: id must match %s", ErrNoDigestKey, i, digestKeyIDPattern)
		}
		if k.ID == FallbackKeyID {
			return fmt.Errorf("%w: key %d: the id %q is reserved for the unkeyed marker", ErrNoDigestKey, i, FallbackKeyID)
		}
		if seen[k.ID] {
			return fmt.Errorf("%w: key %d: duplicate id", ErrNoDigestKey, i)
		}
		seen[k.ID] = true
		if len(k.Secret) < MinDigestSecretBytes {
			return fmt.Errorf("%w: key %q: secret must be at least %d bytes", ErrNoDigestKey, k.ID, MinDigestSecretBytes)
		}
	}
	if len(keys) == 2 && keys[0].Created.Equal(keys[1].Created) {
		return fmt.Errorf("%w: two keys have the same created time, so the newest is ambiguous", ErrNoDigestKey)
	}
	return nil
}

func loadDigestKeys(ks KeySource) ([]DigestKey, error) {
	if ks == nil {
		return nil, ErrNoDigestKey
	}
	keys, err := ks.DigestKeys()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoDigestKey, err)
	}
	if err := ValidateDigestKeys(keys); err != nil {
		return nil, err
	}
	return keys, nil
}

// currentDigestKey is the key that signs: the newest by created time.
func currentDigestKey(ks KeySource) (DigestKey, error) {
	keys, err := loadDigestKeys(ks)
	if err != nil {
		return DigestKey{}, err
	}
	current := keys[0]
	for _, k := range keys[1:] {
		if k.Created.After(current.Created) {
			current = k
		}
	}
	return current, nil
}

// keyedValue is "<key id>:<hex HMAC-SHA256(secret, label, fields...)>".
func keyedValue(key DigestKey, label string, fields ...string) string {
	mac := hmac.New(sha256.New, key.Secret)
	writeField(mac, label)
	for _, f := range fields {
		writeField(mac, f)
	}
	return key.ID + ":" + hex.EncodeToString(mac.Sum(nil))
}

func writeField(h hash.Hash, field string) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(field)))
	_, _ = h.Write(n[:])
	_, _ = h.Write([]byte(field))
}

// DedupFields are the inputs of signal.dedup_key, in the order the ADR
// gives them (decision 1).
type DedupFields struct {
	Type      string
	ProjectID objectids.ProjectID
	// Subject is the subject surrogate; empty for a signal with no subject.
	Subject string
	// Agent is the target agent (application) id; empty when none.
	Agent       string
	Detector    *SignalDetector
	Disposition Disposition
	// ClientKey is the limiter's client key. It is part of the key only
	// when Subject is empty (a signal with no subject, decision 1).
	ClientKey string
	// Labels are the signal's labels its type names in Type.DedupLabels,
	// sorted. Appended only when present, so a type without dedup labels
	// keeps the key it always had.
	Labels []string
}

func (f DedupFields) values() []string {
	var component, name, typ string
	if d := f.Detector; d != nil {
		component, name, typ = d.Component, d.Name, d.Type
	}
	clientKey := ""
	if f.Subject == "" {
		clientKey = f.ClientKey
	}
	out := []string{
		f.Type, strconv.FormatInt(f.ProjectID.Int64(), 10), f.Subject, f.Agent,
		component, name, typ, string(f.Disposition), clientKey,
	}
	return append(out, f.Labels...)
}

// DedupKey is signal.dedup_key, made with the current deployment key.
func DedupKey(ks KeySource, f DedupFields) (string, error) {
	key, err := currentDigestKey(ks)
	if err != nil {
		return "", err
	}
	return keyedValue(key, dedupLabel, f.values()...), nil
}

// subjectWindowKey is the coalescing window key of a subject-keyed type: the
// type, the owning partition and the subject surrogate, made with the
// current deployment key. The partition keeps one window inside one owning
// project, so a window never folds another project's ids.
func subjectWindowKey(ks KeySource, signalType string, projectID objectids.ProjectID, subject string) (string, error) {
	key, err := currentDigestKey(ks)
	if err != nil {
		return "", err
	}
	return keyedValue(key, windowSubjectLabel, signalType, strconv.FormatInt(projectID.Int64(), 10), subject), nil
}

// ContentDigest is the keyed digest of an untrusted part or a stored
// artifact: signal.provenance.digest and signal.evidence digest.
func ContentDigest(ks KeySource, content []byte) (string, error) {
	key, err := currentDigestKey(ks)
	if err != nil {
		return "", err
	}
	return keyedValue(key, digestLabel, purposeContent, string(content)), nil
}

// ClientKeyDigest is the chained keyed digest of the limiter's client key
// (Entry.ClientKeyDigest).
func ClientKeyDigest(ks KeySource, clientKey string) (string, error) {
	key, err := currentDigestKey(ks)
	if err != nil {
		return "", err
	}
	return keyedValue(key, digestLabel, purposeClientKey, clientKey), nil
}

// DigestKeyID is the key id prefix of a keyed value, and false when the
// value is not in the keyed form.
func DigestKeyID(value string) (string, bool) {
	if !keyedValuePattern.MatchString(value) {
		return "", false
	}
	id, _, _ := strings.Cut(value, ":")
	return id, true
}

// VerifyDedupKey reports whether value is the dedup key of f under the key
// its prefix names. Any key the source holds is accepted, so both keys of a
// rotation overlap verify. ErrUnknownDigestKey: the prefix names no held
// key.
func VerifyDedupKey(ks KeySource, f DedupFields, value string) (bool, error) {
	return verifyKeyed(ks, value, dedupLabel, f.values()...)
}

// VerifyContentDigest is VerifyDedupKey for ContentDigest.
func VerifyContentDigest(ks KeySource, content []byte, value string) (bool, error) {
	return verifyKeyed(ks, value, digestLabel, purposeContent, string(content))
}

func verifyKeyed(ks KeySource, value, label string, fields ...string) (bool, error) {
	id, ok := DigestKeyID(value)
	if !ok {
		return false, nil
	}
	keys, err := loadDigestKeys(ks)
	if err != nil {
		return false, err
	}
	for _, k := range keys {
		if k.ID == id {
			return hmac.Equal([]byte(keyedValue(k, label, fields...)), []byte(value)), nil
		}
	}
	return false, ErrUnknownDigestKey
}

// keyedShaped reports whether value has the keyed form. The ledger refuses
// anything else in a digest field, so a clear value cannot be chained there.
func keyedShaped(value string) bool { return keyedValuePattern.MatchString(value) }
