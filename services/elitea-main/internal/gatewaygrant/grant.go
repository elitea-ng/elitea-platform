// Package gatewaygrant mints and verifies the credential grant that
// elitea-main attaches to every elitea.gateway.v1.GatewayService call (issue
// #2973). The LLM gateway forwards the grant unchanged to
// elitea.gateway.v1.ProviderCredentialService on Main's platform listener,
// and Main resolves provider secrets only under a grant it verifies.
//
// WHY A GRANT, NOT THE IDENTITY TUPLE. The gateway holds
// GATEWAY_IDENTITY_SECRET, the HMAC key of the identity tuple, so a tuple
// proves nothing to Main: the gateway could sign any tuple itself. The grant
// key is derived by HKDF-SHA256 from the vault master key ring, which the
// gateway does not need and, after #2974 and #2975, does not hold. Every Main
// replica derives the same key, and no new operator secret exists.
//
// WHAT IT BINDS. The project and the user the call is for, a random call id
// and an expiry (not_after). It carries no secret material: a grant is safe
// to log by its call id. It is not single use; it lives at most MaxLifetime,
// and a realtime session resolves its credentials at session start.
//
// THE SCOPE TOKEN (issue #3501, scope.go). A second value, MACed with the
// same key under its own domain label, binds one grant (by its project and
// call id) to the call's scope: the model the caller asked for, "no
// credential", or the whole project. It travels beside the grant
// (ScopeMetadataKey), so the grant itself keeps its version 1 bytes. A grant
// that arrives without its scope token is refused (issue #3558).
//
// ROTATION. A grant is minted under the ring's ACTIVE key and verified under
// every key of the ring, so a key rotation (#2957) never refuses a grant
// minted a moment before. A grant lives minutes, and nothing is stored.
package gatewaygrant

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

const (
	// MetadataKey is the gRPC metadata key of the grant on a GatewayService
	// call. The gateway sends the same value in the request body of a
	// ProviderCredentialService call.
	MetadataKey = "x-elitea-credential-grant"
	// KeyInfo is the HKDF info string of the grant key.
	KeyInfo = "elitea/gateway-credential-grant/v1"
	// MaxLifetime caps a grant: the call's deadline when it is sooner.
	MaxLifetime = 15 * time.Minute
	// MaxEncodedBytes bounds a grant before it is decoded.
	MaxEncodedBytes = 256

	// version is the grant layout. Version 3 holds the user as GUID bytes;
	// versions 1 and 2 held the user as a number and are refused.
	version    = 3
	projectLen = 16
	userLen    = 16
	callIDLen  = 16
	macLen     = sha256.Size
	// payload: version (1), not_after unix ms (8), project GUID (16 raw
	// bytes), user GUID (16 raw bytes, all zero for a call with no user), call
	// id (16).
	payloadLen = 1 + 8 + projectLen + userLen + callIDLen
	grantLen   = payloadLen + macLen

	// Byte offsets inside the payload.
	projectOff = 9
	userOff    = projectOff + projectLen
	callIDOff  = userOff + userLen
)

// Claims is what a verified grant says.
type Claims struct {
	ProjectID objectids.ProjectID
	// UserID is the user the call is for. The zero id is a call with no user
	// (a project-scoped check); a grant never carries the nil GUID as a user.
	UserID objectids.UserID
	// CallID is the grant's random id, as 32 lower-case hex characters. Safe
	// to log.
	CallID   string
	NotAfter time.Time
	// Scope and Model are the call's binding. Verify sets ScopeProject;
	// ApplyScope narrows it from the scope token. Model is caller data:
	// never log it.
	Scope Scope
	Model string
}

// Refusal reasons. Each is a bounded label, never a value from the grant.
var (
	ErrMissing   = errors.New("credential grant: missing")
	ErrMalformed = errors.New("credential grant: malformed")
	ErrSignature = errors.New("credential grant: signature does not verify")
	ErrExpired   = errors.New("credential grant: expired")
	ErrLifetime  = errors.New("credential grant: lifetime exceeds the maximum")
)

// Reason maps a Verify error to its bounded label: missing, malformed,
// signature, expired or lifetime.
func Reason(err error) string {
	switch {
	case errors.Is(err, ErrMissing):
		return "missing"
	case errors.Is(err, ErrSignature):
		return "signature"
	case errors.Is(err, ErrExpired):
		return "expired"
	case errors.Is(err, ErrLifetime):
		return "lifetime"
	default:
		return "malformed"
	}
}

type key struct {
	kid string
	mac []byte
}

// deriveKeys derives the grant key of every ring kid through vaultseal, the
// one HKDF over the vault master key (issue 2957), so a key rotation covers
// it: minted under the active kid, verified under every kid. A grant is never
// stored, so nothing is re-sealed (vaultrotation.StatelessLabels).
func deriveKeys(ring *vaultkey.Ring) ([]key, string, error) {
	if ring == nil {
		return nil, "", errors.New("credential grant: the vault key ring is required")
	}
	if len(ring.KeyIDs()) == 0 {
		return nil, "", errors.New("credential grant: the vault key ring holds no key")
	}
	derived, err := vaultseal.DeriveKeys(ring, KeyInfo)
	if err != nil {
		return nil, "", fmt.Errorf("credential grant: derive the key: %w", err)
	}
	keys := make([]key, 0, len(derived))
	for _, kid := range ring.KeyIDs() {
		keys = append(keys, key{kid: kid, mac: derived[kid]})
	}
	return keys, ring.Active(), nil
}

// Minter mints grants and scope tokens under the ring's active key. It is
// safe for concurrent use.
type Minter struct {
	key  []byte
	now  func() time.Time
	rand func([]byte) error
}

// NewMinter derives the minting key from ring. A nil or empty ring is an
// error: a gateway call without a grant cannot resolve a credential, so a
// Main that cannot mint must say so at start-up.
func NewMinter(ring *vaultkey.Ring) (*Minter, error) {
	keys, active, err := deriveKeys(ring)
	if err != nil {
		return nil, err
	}
	m := &Minter{now: time.Now, rand: func(b []byte) error { _, err := rand.Read(b); return err }}
	for _, k := range keys {
		if k.kid == active {
			m.key = k.mac
		} else {
			clear(k.mac)
		}
	}
	if m.key == nil {
		return nil, errors.New("credential grant: the ring's active key is not in the ring")
	}
	return m, nil
}

// Mint returns the encoded grant and its call id for one call made for
// projectID and userID. deadline is the call's deadline, or the zero time:
// not_after is the sooner of the deadline and now + MaxLifetime. A project
// id that is not a GUID (the zero id, the nil GUID) is an error; the user id
// may be the zero id (a call with no user, such as a project-scoped check).
func (m *Minter) Mint(projectID objectids.ProjectID, userID objectids.UserID, deadline time.Time) (string, string, error) {
	if m == nil || m.key == nil {
		return "", "", errors.New("credential grant: no minter")
	}
	if !projectID.Valid() {
		return "", "", errors.New("credential grant: the project id must be a GUID")
	}
	now := m.now()
	notAfter := now.Add(MaxLifetime)
	if !deadline.IsZero() && deadline.Before(notAfter) {
		notAfter = deadline
	}
	payload := make([]byte, payloadLen, grantLen)
	payload[0] = version
	binary.BigEndian.PutUint64(payload[1:9], uint64(notAfter.UnixMilli())) //nolint:gosec // a time after 1970
	copy(payload[projectOff:userOff], projectID[:])
	copy(payload[userOff:callIDOff], userID[:])
	if err := m.rand(payload[callIDOff:payloadLen]); err != nil {
		return "", "", fmt.Errorf("credential grant: call id: %w", err)
	}
	grant := append(payload, sign(m.key, payload)...)
	return base64.RawURLEncoding.EncodeToString(grant), fmt.Sprintf("%x", payload[callIDOff:payloadLen]), nil
}

// Verifier verifies grants and scope tokens under every key of the ring. It
// is safe for concurrent use.
type Verifier struct {
	keys [][]byte
	now  func() time.Time
}

// NewVerifier derives one verification key per ring key.
func NewVerifier(ring *vaultkey.Ring) (*Verifier, error) {
	keys, _, err := deriveKeys(ring)
	if err != nil {
		return nil, err
	}
	v := &Verifier{now: time.Now}
	for _, k := range keys {
		v.keys = append(v.keys, k.mac)
	}
	return v, nil
}

// Verify decodes and verifies an encoded grant. The MAC is compared in
// constant time under every ring key before any field is trusted. A refusal
// wraps one of the Err* reasons and never echoes the grant.
func (v *Verifier) Verify(encoded string) (Claims, error) {
	if v == nil || len(v.keys) == 0 {
		return Claims{}, errors.New("credential grant: no verifier")
	}
	if encoded == "" {
		return Claims{}, ErrMissing
	}
	if len(encoded) > MaxEncodedBytes {
		return Claims{}, ErrMalformed
	}
	grant, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(grant) != grantLen {
		return Claims{}, ErrMalformed
	}
	payload, mac := grant[:payloadLen], grant[payloadLen:]
	matched := false
	for _, k := range v.keys {
		if hmac.Equal(sign(k, payload), mac) {
			matched = true
		}
	}
	if !matched {
		return Claims{}, ErrSignature
	}
	if payload[0] != version {
		return Claims{}, ErrMalformed
	}
	notAfterMillis := int64(binary.BigEndian.Uint64(payload[1:9])) //nolint:gosec // MACed by Main
	userID := objectids.UserID(payload[userOff:callIDOff])
	projectID := objectids.ProjectID(payload[projectOff:userOff])
	if !projectID.Valid() || notAfterMillis <= 0 {
		return Claims{}, ErrMalformed
	}
	claims := Claims{
		ProjectID: projectID,
		UserID:    userID,
		CallID:    fmt.Sprintf("%x", payload[callIDOff:payloadLen]),
		NotAfter:  time.UnixMilli(notAfterMillis),
		Scope:     ScopeProject,
	}
	now := v.now()
	if !now.Before(claims.NotAfter) {
		return claims, ErrExpired
	}
	// A grant that claims to live longer than any Main mints is not one of
	// Main's, whatever its MAC says; the bound also keeps a clock skew
	// between replicas from widening the window.
	if claims.NotAfter.Sub(now) > MaxLifetime+time.Minute {
		return claims, ErrLifetime
	}
	return claims, nil
}

func sign(key, payload []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return mac.Sum(nil)
}
