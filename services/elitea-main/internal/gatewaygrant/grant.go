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
// WHAT IT BINDS. The project and the user the call is for, a random call id,
// an expiry (not_after) and the call's scope (issue #3501):
//
//   - ScopeModel: the model the caller asked for, as the request names it.
//     Main resolves only the rows that this model can use (credentialgrpc).
//   - ScopeNone: a call that resolves no credential (the model list, a
//     connection check, a metered call). Main resolves nothing for it.
//   - ScopeProject: a call whose model Main could not read before the body
//     left the edge. Main resolves what any call of the project may use.
//
// It carries no secret material: a grant is safe to log by its call id. It
// is not single use; it lives at most MaxLifetime, and a realtime session
// resolves its credentials at session start.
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
	"strings"
	"time"
	"unicode"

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
	// MaxEncodedBytes bounds a grant before it is decoded. A version 2
	// grant with a MaxModelBytes model encodes to 315 bytes.
	MaxEncodedBytes = 512
	// MaxModelBytes bounds the model a grant binds. A longer model is not
	// bound: the call gets ScopeProject (BindingFor).
	MaxModelBytes = 128

	// version1 is the grant of #2973: no scope, read as ScopeProject. An
	// older Main replica mints it during a rolling upgrade, and it expires
	// within MaxLifetime.
	version1  = 1
	version   = 2
	callIDLen = 16
	macLen    = sha256.Size
	// The common payload: version (1), not_after unix ms (8), project (8),
	// user (8), call id (16).
	headLen = 1 + 8 + 8 + 8 + callIDLen
	// Version 2 adds the scope (1), the model length (1) and the model.
	v2FixedLen = headLen + 1 + 1
)

// Scope is what a grant lets Main resolve.
type Scope uint8

// The scopes. The values travel in the grant; never renumber one.
const (
	// ScopeProject resolves what any call of the grant's project may use.
	ScopeProject Scope = 1
	// ScopeModel resolves only the rows the bound model can use.
	ScopeModel Scope = 2
	// ScopeNone resolves nothing.
	ScopeNone Scope = 3
)

// String is the bounded log label of the scope.
func (s Scope) String() string {
	switch s {
	case ScopeProject:
		return "project"
	case ScopeModel:
		return "model"
	case ScopeNone:
		return "none"
	default:
		return "unknown"
	}
}

// Binding is the scope one call is minted with.
type Binding struct {
	Scope Scope
	// Model is the model the caller asked for, as the request names it. Set
	// only with ScopeModel.
	Model string
}

// Binding constructors.
var (
	// BindNone is a call that resolves no credential.
	BindNone = Binding{Scope: ScopeNone}
	// BindProject is a call whose model is not known at the edge.
	BindProject = Binding{Scope: ScopeProject}
)

// BindingFor binds model. An empty model resolves nothing (the gateway
// refuses a call without one before it reads a credential). A model longer
// than MaxModelBytes, or one with a control character, gets ScopeProject.
func BindingFor(model string) Binding {
	if model == "" {
		return BindNone
	}
	if len(model) > MaxModelBytes || strings.ContainsFunc(model, unicode.IsControl) {
		return BindProject
	}
	return Binding{Scope: ScopeModel, Model: model}
}

// Claims is what a verified grant says.
type Claims struct {
	ProjectID int64
	UserID    int64
	// CallID is the grant's random id, as 32 lower-case hex characters. Safe
	// to log.
	CallID   string
	NotAfter time.Time
	// Scope and Model are the call's binding. A version 1 grant reads as
	// ScopeProject. Model is caller data: never log it.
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

// Minter mints grants under the ring's active key. It is safe for concurrent
// use.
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
// projectID and userID with binding. deadline is the call's deadline, or the
// zero time: not_after is the sooner of the deadline and now + MaxLifetime.
// A project id that is not positive is an error; the user id may be 0 (a
// call with no user, such as a project-scoped check). A binding that
// BindingFor would not return is an error.
func (m *Minter) Mint(projectID, userID int64, deadline time.Time, binding Binding) (string, string, error) {
	if m == nil || m.key == nil {
		return "", "", errors.New("credential grant: no minter")
	}
	if projectID <= 0 || userID < 0 {
		return "", "", errors.New("credential grant: the project id must be positive and the user id not negative")
	}
	if !binding.valid() {
		return "", "", errors.New("credential grant: the binding is not valid")
	}
	now := m.now()
	notAfter := now.Add(MaxLifetime)
	if !deadline.IsZero() && deadline.Before(notAfter) {
		notAfter = deadline
	}
	payloadLen := v2FixedLen + len(binding.Model)
	payload := make([]byte, payloadLen, payloadLen+macLen)
	payload[0] = version
	binary.BigEndian.PutUint64(payload[1:9], uint64(notAfter.UnixMilli())) //nolint:gosec // a time after 1970
	binary.BigEndian.PutUint64(payload[9:17], uint64(projectID))           //nolint:gosec // positive, checked above
	binary.BigEndian.PutUint64(payload[17:25], uint64(userID))             //nolint:gosec // not negative, checked above
	if err := m.rand(payload[25:headLen]); err != nil {
		return "", "", fmt.Errorf("credential grant: call id: %w", err)
	}
	payload[headLen] = byte(binding.Scope)
	payload[headLen+1] = byte(len(binding.Model))
	copy(payload[v2FixedLen:], binding.Model)
	grant := append(payload, sign(m.key, payload)...)
	return base64.RawURLEncoding.EncodeToString(grant), fmt.Sprintf("%x", payload[25:headLen]), nil
}

// valid reports a binding BindingFor can return: a model only with
// ScopeModel, and then a bounded one without a control character.
func (b Binding) valid() bool {
	switch b.Scope {
	case ScopeModel:
		return b.Model != "" && len(b.Model) <= MaxModelBytes && !strings.ContainsFunc(b.Model, unicode.IsControl)
	case ScopeNone, ScopeProject:
		return b.Model == ""
	default:
		return false
	}
}

// Verifier verifies grants under every key of the ring. It is safe for
// concurrent use.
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
	if err != nil || len(grant) < headLen+macLen {
		return Claims{}, ErrMalformed
	}
	payload, mac := grant[:len(grant)-macLen], grant[len(grant)-macLen:]
	matched := false
	for _, k := range v.keys {
		if hmac.Equal(sign(k, payload), mac) {
			matched = true
		}
	}
	if !matched {
		return Claims{}, ErrSignature
	}
	binding, ok := decodeBinding(payload)
	if !ok {
		return Claims{}, ErrMalformed
	}
	notAfterMillis := int64(binary.BigEndian.Uint64(payload[1:9])) //nolint:gosec // MACed by Main
	projectID := int64(binary.BigEndian.Uint64(payload[9:17]))     //nolint:gosec // MACed by Main
	userID := int64(binary.BigEndian.Uint64(payload[17:25]))       //nolint:gosec // MACed by Main
	if projectID <= 0 || userID < 0 || notAfterMillis <= 0 {
		return Claims{}, ErrMalformed
	}
	claims := Claims{
		ProjectID: projectID,
		UserID:    userID,
		CallID:    fmt.Sprintf("%x", payload[25:headLen]),
		NotAfter:  time.UnixMilli(notAfterMillis),
		Scope:     binding.Scope,
		Model:     binding.Model,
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

// decodeBinding reads the binding of a MACed payload: a version 1 payload is
// ScopeProject, a version 2 payload names its scope and model, and anything
// else is malformed.
func decodeBinding(payload []byte) (Binding, bool) {
	switch {
	case payload[0] == version1 && len(payload) == headLen:
		return BindProject, true
	case payload[0] == version && len(payload) >= v2FixedLen && len(payload) == v2FixedLen+int(payload[headLen+1]):
		binding := Binding{Scope: Scope(payload[headLen]), Model: string(payload[v2FixedLen:])}
		return binding, binding.valid()
	default:
		return Binding{}, false
	}
}

func sign(key, payload []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return mac.Sum(nil)
}
