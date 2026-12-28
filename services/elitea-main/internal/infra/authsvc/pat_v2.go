package authsvc

// Personal access tokens v2 (issue 2960, shared 0369).
//
// A v2 token is `elitea_pat_<lookup number>_<secret>`:
//
//   - `elitea_pat_` lets secret scanners recognise a leaked token;
//   - the lookup number is auth_core__token.lookup_no, a handle and not a secret
//     and not an object id (the id of a token is a GUID, ADR-0068). A token made
//     before the upgrade has its old number there, so it keeps working;
//   - the secret is 32 random bytes from crypto/rand, unpadded base64url
//     (43 characters).
//
// The row stores secret_hash = SHA-256(the 32 secret bytes) and nothing else
// about the secret. The hash is fast on purpose: the secret carries 256 bits
// of randomness, so a slow key-derivation function adds nothing and costs
// every request. The validator compares the hash in constant time.
//
// The plaintext exists in the issuing response only. Nothing in this file
// logs it, and String on the issued value is redacted.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// PATv2Prefix starts every v2 personal access token.
const PATv2Prefix = "elitea_pat_"

// patV2SecretBytes is the entropy of one v2 secret.
const patV2SecretBytes = 32

// patV2SecretLength is the unpadded base64url length of the secret.
var patV2SecretLength = base64.RawURLEncoding.EncodedLen(patV2SecretBytes)

// The credential formats an authenticated personal access token can have.
// auth.User.CredentialFormat carries one, so audit and metrics can count
// legacy use (input for issue 2961).
const (
	PATFormatV2     = "v2"
	PATFormatLegacy = "legacy"
)

// PATv2Secret is a minted secret and the hash to store for it. Its default
// string forms are redacted, so a logged value shows no secret.
type PATv2Secret struct {
	encoded string
	hash    []byte
}

// Hash is the SHA-256 to store in auth_core__token.secret_hash.
func (s PATv2Secret) Hash() []byte { return append([]byte(nil), s.hash...) }

// Bearer is the full token for the row with this lookup number. It is shown once.
func (s PATv2Secret) Bearer(lookupNo int64) string {
	return PATv2Prefix + strconv.FormatInt(lookupNo, 10) + "_" + s.encoded
}

func (s PATv2Secret) String() string   { return "authsvc.PATv2Secret{redacted}" }
func (s PATv2Secret) GoString() string { return s.String() }

// NewPATv2Secret mints one secret from crypto/rand.
func NewPATv2Secret() (PATv2Secret, error) {
	raw := make([]byte, patV2SecretBytes)
	if _, err := rand.Read(raw); err != nil {
		return PATv2Secret{}, fmt.Errorf("generate personal access token secret: %w", err)
	}
	sum := sha256.Sum256(raw)
	return PATv2Secret{encoded: base64.RawURLEncoding.EncodeToString(raw), hash: sum[:]}, nil
}

// IsPATv2 reports whether a bearer has the v2 prefix. A value with the prefix
// is never sent to the legacy JWT parser.
func IsPATv2(token string) bool { return strings.HasPrefix(token, PATv2Prefix) }

// PATv2Display is the list form of a v2 token: the prefix and the lookup
// number, with no part of the secret.
func PATv2Display(lookupNo int64) string {
	return PATv2Prefix + strconv.FormatInt(lookupNo, 10) + "_…"
}

var errMalformedPATv2 = errors.New("personal access token is not in the v2 form")

// parsePATv2 splits a v2 bearer into the lookup number and the SHA-256 of its
// secret bytes. It refuses every value that the issuer cannot produce: a
// non-canonical number, a GUID in its place, a secret that is not exactly 32 bytes of canonical
// unpadded base64url.
func parsePATv2(token string) (int64, [sha256.Size]byte, error) {
	rest, ok := strings.CutPrefix(token, PATv2Prefix)
	if !ok {
		return 0, [sha256.Size]byte{}, errMalformedPATv2
	}
	idPart, secretPart, ok := strings.Cut(rest, "_")
	if !ok || len(secretPart) != patV2SecretLength {
		return 0, [sha256.Size]byte{}, errMalformedPATv2
	}
	id, err := strconv.ParseInt(idPart, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != idPart {
		return 0, [sha256.Size]byte{}, errMalformedPATv2
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(secretPart)
	if err != nil || len(raw) != patV2SecretBytes {
		return 0, [sha256.Size]byte{}, errMalformedPATv2
	}
	return id, sha256.Sum256(raw), nil
}

// patV2HashMatches compares the stored hash with the presented one in
// constant time. A stored value that is not a SHA-256 (a legacy row has
// none) never matches.
func patV2HashMatches(stored []byte, presented [sha256.Size]byte) bool {
	if len(stored) != sha256.Size {
		return false
	}
	return subtle.ConstantTimeCompare(stored, presented[:]) == 1
}
