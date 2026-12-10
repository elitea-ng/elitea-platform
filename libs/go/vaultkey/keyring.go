// Package vaultkey is the vault master key ring: several Fernet keys, each
// under a key id (kid), one of them active.
//
// The platform wraps every project vault key (a row of centry.secrets_key)
// with a master key. With one key and no record of which key wrapped a row,
// that key could never be replaced while the platform runs. A ring records the
// kid beside each wrapped row, so a row wrapped under an older kid stays
// readable while new rows are wrapped under the active one (issue 2956), and a
// later re-wrap can move every row to a new kid (issue 2957).
//
// A ring comes from a KeySource. FileSource reads a mounted JSON file, the
// preferred source, because a key in the process environment is readable by
// anything that can read the process environment or a crash dump. A single
// legacy key (the SECRETS_MASTER_KEY variable) is a one-key ring whose kid is
// LegacyKeyID; a row without a kid was wrapped by that key.
//
// No error, String or GoString of this package carries key material. Errors
// name the kid, the variable or the rule that failed, never a key.
package vaultkey

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/secretstrength"
)

const (
	// LegacyKeyID is the kid of a row wrapped before the ring existed (a row
	// whose key id is NULL), and the kid a single SECRETS_MASTER_KEY becomes.
	LegacyKeyID = "legacy"
	// FileEnvVar names the mounted key-ring file.
	FileEnvVar = "ELITEA_VAULT_KEYRING_FILE"
	// MaxKeys bounds a ring. A rotation needs two kids at a time; the bound
	// leaves room for an overlap of several rotations.
	MaxKeys = 16
	// MaxFileBytes bounds the key-ring file. Sixteen kids of 32 characters
	// with their 44-character keys fit with a wide margin.
	MaxFileBytes = 16 << 10

	encodedKeyBytes = 44
	rawKeyBytes     = 32
)

var (
	// ErrUnknownKeyID is the class of every UnknownKeyIDError, for errors.Is.
	ErrUnknownKeyID = errors.New("vaultkey: unknown key id")
	// ErrMalformed is the class of every refusal of a ring's shape or keys.
	ErrMalformed = errors.New("vaultkey: malformed key ring")

	keyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

// UnknownKeyIDError reports a stored row whose kid the ring does not hold. It
// names the kid so an operator can tell which key is missing from the ring;
// a kid is a label, not key material.
type UnknownKeyIDError struct {
	KeyID string
}

func (e *UnknownKeyIDError) Error() string {
	return fmt.Sprintf("vault key id %q is not in the vault key ring", e.KeyID)
}

// Is makes errors.Is(err, ErrUnknownKeyID) hold for every UnknownKeyIDError.
func (e *UnknownKeyIDError) Is(target error) bool { return target == ErrUnknownKeyID }

// ValidKeyID reports whether kid has the kid format: 1 to 32 characters of
// lower-case letters, digits, "_" and "-", starting with a letter or a digit.
func ValidKeyID(kid string) bool { return keyIDPattern.MatchString(kid) }

// RowKeyID is the kid of a stored row: the stored value, or LegacyKeyID when
// the column is NULL or empty (every row written before the ring existed).
func RowKeyID(stored *string) string {
	if stored == nil || *stored == "" {
		return LegacyKeyID
	}
	return *stored
}

// Ring is an immutable set of Fernet keys by kid with one active kid. Its
// methods are safe for concurrent use until Destroy. Keys are held in their
// 44-character base64url encoding.
type Ring struct {
	active string
	keys   map[string][]byte
}

// New builds a ring from encoded keys. It copies every key, so the caller may
// clear its own copies afterwards. It refuses an invalid kid, a missing active
// kid, a key that is not a 32-byte base64url Fernet key, a key published in
// the source repository, and two kids that hold the same key (a rotation
// between them would change nothing while it looked done).
func New(active string, keys map[string][]byte) (*Ring, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: the ring holds no keys", ErrMalformed)
	}
	if len(keys) > MaxKeys {
		return nil, fmt.Errorf("%w: the ring holds %d keys, more than %d", ErrMalformed, len(keys), MaxKeys)
	}
	if !ValidKeyID(active) {
		return nil, fmt.Errorf("%w: the active key id is not a valid key id", ErrMalformed)
	}
	ring := &Ring{active: active, keys: make(map[string][]byte, len(keys))}
	raws := make(map[string][]byte, len(keys))
	defer func() {
		for _, raw := range raws {
			clear(raw)
		}
	}()
	for _, kid := range sortedKeyIDs(keys) {
		encoded := keys[kid]
		if !ValidKeyID(kid) {
			ring.Destroy()
			return nil, fmt.Errorf("%w: a key id is not a valid key id (1 to 32 of a-z, 0-9, '_' and '-', "+
				"starting with a letter or a digit)", ErrMalformed)
		}
		raw, ok := decodeKey(encoded)
		if !ok {
			ring.Destroy()
			return nil, fmt.Errorf("%w: the key of key id %q is not a base64url-encoded 32-byte Fernet key", ErrMalformed, kid)
		}
		if secretstrength.Burned(string(encoded)) {
			clear(raw)
			ring.Destroy()
			return nil, fmt.Errorf("%w: the key of key id %q was published in the source repository "+
				"and must be treated as known", ErrMalformed, kid)
		}
		for other, otherRaw := range raws {
			if subtle.ConstantTimeCompare(raw, otherRaw) == 1 {
				clear(raw)
				ring.Destroy()
				first, second := other, kid
				if second < first {
					first, second = second, first
				}
				return nil, fmt.Errorf("%w: key ids %q and %q hold the same key", ErrMalformed, first, second)
			}
		}
		raws[kid] = raw
		ring.keys[kid] = append([]byte(nil), encoded...)
	}
	if _, ok := ring.keys[active]; !ok {
		ring.Destroy()
		return nil, fmt.Errorf("%w: the active key id %q has no key in the ring", ErrMalformed, active)
	}
	return ring, nil
}

// Single is the one-key ring of a single master key under kid.
func Single(kid string, encoded []byte) (*Ring, error) {
	return New(kid, map[string][]byte{kid: encoded})
}

// fileRing is the key-ring file's shape.
type fileRing struct {
	Active *string         `json:"active"`
	Keys   json.RawMessage `json:"keys"`
}

// Parse reads the key-ring file format:
//
//	{"active": "<kid>", "keys": {"<kid>": "<base64url Fernet key>", ...}}
//
// Unknown fields, trailing data, a kid listed twice and a non-string key are
// refused, as well as everything New refuses.
func Parse(data []byte) (*Ring, error) {
	if len(data) == 0 || len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%w: the key ring must be 1 to %d bytes of JSON", ErrMalformed, MaxFileBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var parsed fileRing
	if err := decoder.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("%w: the key ring is not a JSON object of active and keys", ErrMalformed)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: the key ring has data after its JSON object", ErrMalformed)
	}
	if parsed.Active == nil {
		return nil, fmt.Errorf("%w: the key ring names no active key id", ErrMalformed)
	}
	keys, err := parseKeys(parsed.Keys)
	defer func() {
		for _, key := range keys {
			clear(key)
		}
		clear(parsed.Keys)
	}()
	if err != nil {
		return nil, err
	}
	return New(*parsed.Active, keys)
}

// parseKeys decodes the keys object token by token, because a JSON map decode
// keeps the last of two equal names silently and a repeated kid must be an
// error, not a choice.
func parseKeys(raw json.RawMessage) (map[string][]byte, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fmt.Errorf("%w: the key ring has no keys object", ErrMalformed)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("%w: keys must be a JSON object of key id to key", ErrMalformed)
	}
	keys := map[string][]byte{}
	for decoder.More() {
		token, err := decoder.Token()
		kid, isString := token.(string)
		if err != nil || !isString {
			return keys, fmt.Errorf("%w: keys must be a JSON object of key id to key", ErrMalformed)
		}
		if _, seen := keys[kid]; seen {
			return keys, fmt.Errorf("%w: key id %q is listed twice", ErrMalformed, kid)
		}
		if !ValidKeyID(kid) {
			return keys, fmt.Errorf("%w: a key id is not a valid key id (1 to 32 of a-z, 0-9, '_' and '-', "+
				"starting with a letter or a digit)", ErrMalformed)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return keys, fmt.Errorf("%w: the key of key id %q is not valid JSON", ErrMalformed, kid)
		}
		trimmed := bytes.TrimSpace(value)
		var encoded string
		if len(trimmed) == 0 || trimmed[0] != '"' || json.Unmarshal(trimmed, &encoded) != nil {
			clear(value)
			return keys, fmt.Errorf("%w: the key of key id %q is not a JSON string", ErrMalformed, kid)
		}
		clear(value)
		keys[kid] = []byte(encoded)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return keys, fmt.Errorf("%w: keys must be a JSON object of key id to key", ErrMalformed)
	}
	return keys, nil
}

// Active is the kid new rows are wrapped under.
func (r *Ring) Active() string {
	if r == nil {
		return ""
	}
	return r.active
}

// KeyIDs lists the ring's kids in sorted order.
func (r *Ring) KeyIDs() []string {
	if r == nil {
		return nil
	}
	return sortedKeyIDs(r.keys)
}

// Has reports whether the ring holds kid.
func (r *Ring) Has(kid string) bool {
	if r == nil {
		return false
	}
	_, ok := r.keys[kid]
	return ok
}

// Key returns a copy of kid's key in its 44-character encoding, or an
// UnknownKeyIDError. The caller owns the copy and should clear it.
func (r *Ring) Key(kid string) ([]byte, error) {
	if r == nil {
		return nil, &UnknownKeyIDError{KeyID: kid}
	}
	encoded, ok := r.keys[kid]
	if !ok {
		return nil, &UnknownKeyIDError{KeyID: kid}
	}
	return append([]byte(nil), encoded...), nil
}

// Raw returns a copy of kid's key as its 32 bytes, or an UnknownKeyIDError.
func (r *Ring) Raw(kid string) ([]byte, error) {
	encoded, err := r.Key(kid)
	if err != nil {
		return nil, err
	}
	defer clear(encoded)
	raw, ok := decodeKey(encoded)
	if !ok {
		// New validated every key; reaching this means the ring was destroyed.
		return nil, &UnknownKeyIDError{KeyID: kid}
	}
	return raw, nil
}

// HoldsKey reports, in constant time over the key bytes, whether kid's key is
// encoded (compared as the decoded 32 bytes, so two spellings of one key
// agree).
func (r *Ring) HoldsKey(kid string, encoded []byte) bool {
	mine, err := r.Raw(kid)
	if err != nil {
		return false
	}
	defer clear(mine)
	theirs, ok := decodeKey(encoded)
	if !ok {
		return false
	}
	defer clear(theirs)
	return subtle.ConstantTimeCompare(mine, theirs) == 1
}

// Clone returns an independent copy that its owner may Destroy.
func (r *Ring) Clone() *Ring {
	if r == nil {
		return nil
	}
	clone := &Ring{active: r.active, keys: make(map[string][]byte, len(r.keys))}
	for kid, encoded := range r.keys {
		clone.keys[kid] = append([]byte(nil), encoded...)
	}
	return clone
}

// Destroy clears the ring's key bytes. The ring must not be used afterwards.
func (r *Ring) Destroy() {
	if r == nil {
		return
	}
	for kid, encoded := range r.keys {
		clear(encoded)
		delete(r.keys, kid)
	}
}

// String names the active kid and the kids, never a key, so a ring that
// reaches a log line or a %v leaks nothing.
func (r *Ring) String() string {
	if r == nil {
		return "vaultkey.Ring(nil)"
	}
	return fmt.Sprintf("vaultkey.Ring{active=%s keys=[%s]}", r.active, strings.Join(r.KeyIDs(), ","))
}

// GoString is String, for %#v.
func (r *Ring) GoString() string { return r.String() }

// KeySource loads a ring. FileSource is the one in use; a KMS or a Vault
// Transit source is a later implementation of the same interface.
type KeySource interface {
	Load(ctx context.Context) (*Ring, error)
}

// FileSource loads a ring from the mounted key-ring file at Path.
type FileSource struct {
	Path string
}

// Load reads and parses the file. Every error names the file's variable and
// the rule, never the file's content.
func (s FileSource) Load(ctx context.Context) (*Ring, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := ReadFile(s.Path)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	ring, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", FileEnvVar, err)
	}
	return ring, nil
}

func sortedKeyIDs[V any](keys map[string]V) []string {
	ids := make([]string, 0, len(keys))
	for kid := range keys {
		ids = append(ids, kid)
	}
	sort.Strings(ids)
	return ids
}

// decodeKey returns the 32 bytes of a 44-character base64url Fernet key.
// Whitespace is refused: a key in a JSON string has no reason to carry any.
func decodeKey(encoded []byte) ([]byte, bool) {
	if len(encoded) != encodedKeyBytes || bytes.ContainsAny(encoded, " \t\r\n") {
		return nil, false
	}
	decoded := make([]byte, base64.URLEncoding.DecodedLen(len(encoded)))
	n, err := base64.URLEncoding.Decode(decoded, encoded)
	if err != nil || n != rawKeyBytes {
		clear(decoded)
		return nil, false
	}
	return decoded[:n], true
}
