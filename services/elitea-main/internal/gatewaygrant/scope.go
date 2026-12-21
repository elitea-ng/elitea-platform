package gatewaygrant

// scope.go — the scope token of a grant (issue #3501).
//
// WHY A SECOND VALUE. The grant's bytes are what elitea-main and the gateway
// of the release before read: an old gateway parses exactly the version 1
// shape to key its cache, and an old elitea-main verifies exactly that shape.
// A grant of another shape fails both, and in a rolling upgrade some pods of
// each service are old. So the grant stays as it is, and the binding travels
// as its own token:
//
//   - new Main, old gateway: the old gateway forwards the grant only; Main
//     resolves with the project scope, as before.
//   - old Main, new gateway: the gateway gets no scope token and forwards
//     none; Main resolves with the project scope.
//   - a call minted by a new Main and resolved by an old Main replica: the
//     old replica ignores the unknown request field; project scope.
//   - new Main, new gateway: Main applies the scope.
//
// Issue #3558 closed that: every release since the one that introduced the
// token carries it, so a model-route grant that arrives without its scope
// token is refused (ErrScopeMissing), never widened to the project scope. The
// notes above describe the rollout this change ended: a gateway or Main
// replica of a release before the token can no longer be paired with this
// Main.
//
// FORMAT. version (1), project (8), call id (16), scope (1), model length
// (1), model, then HMAC-SHA256 under the grant key over scopeDomain and the
// payload. The domain label keeps a scope token from ever verifying as a
// grant, and a grant from ever verifying as a scope token.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"unicode"
)

const (
	// ScopeMetadataKey is the gRPC metadata key of the scope token on a
	// GatewayService call. The gateway sends the same value in the
	// grant_scope field of a ProviderCredentialService request.
	ScopeMetadataKey = "x-elitea-credential-scope"
	// MaxModelBytes bounds the model a scope token binds: the most its
	// length byte holds. A longer model resolves nothing (BindingFor).
	MaxModelBytes = 255
	// MaxScopeEncodedBytes bounds a scope token before it is decoded. The
	// longest one encodes to 419 bytes.
	MaxScopeEncodedBytes = 512

	scopeVersion  = 1
	scopeDomain   = "elitea/gateway-credential-scope/v1\x00"
	scopeFixedLen = 1 + 8 + callIDLen + 1 + 1
)

// Scope is what a grant lets Main resolve.
type Scope uint8

// The scopes. The values travel in the scope token; never renumber one.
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
// than MaxModelBytes, or one with a control character, also resolves
// nothing: the caller writes the model, so a model that cannot be bound must
// never widen the call to the project scope.
func BindingFor(model string) Binding {
	if model == "" || len(model) > MaxModelBytes || strings.ContainsFunc(model, unicode.IsControl) {
		return BindNone
	}
	return Binding{Scope: ScopeModel, Model: model}
}

// valid reports a binding BindingFor can return.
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

// ErrScope is a scope token that is malformed, not Main's, or not for the
// grant it travels with.
var ErrScope = errors.New("credential grant: the scope token does not verify for this grant")

// ErrScopeMissing is a grant that arrived without its scope token (issue
// #3558). The grant alone no longer resolves anything: a component that
// strips the token must not widen the call to the project scope.
var ErrScopeMissing = errors.New("credential grant: the grant has no scope token")

// MintScope returns the scope token that binds grant (Mint's first result)
// to binding. The token copies the grant's project and call id bytes.
func (m *Minter) MintScope(grant string, binding Binding) (string, error) {
	if m == nil || m.key == nil {
		return "", errors.New("credential grant: no minter")
	}
	ref, ok := grantRef(grant)
	if !ok {
		return "", errors.New("credential grant: the scope token needs a version 1 grant")
	}
	if !binding.valid() {
		return "", errors.New("credential grant: the binding is not valid")
	}
	payload := make([]byte, 0, scopeFixedLen+len(binding.Model)+macLen)
	payload = append(payload, scopeVersion)
	payload = append(payload, ref...)
	payload = append(payload, byte(binding.Scope), byte(len(binding.Model)))
	payload = append(payload, binding.Model...)
	return base64.RawURLEncoding.EncodeToString(append(payload, signScope(m.key, payload)...)), nil
}

// ApplyScope narrows claims, which Verify returned for grant, with the scope
// token that came with the grant. An empty token is ErrScopeMissing (issue
// #3558): it never keeps ScopeProject. A token that does not verify, or names
// another grant, is ErrScope.
func (v *Verifier) ApplyScope(claims Claims, grant, encoded string) (Claims, error) {
	if v == nil || len(v.keys) == 0 {
		return Claims{}, errors.New("credential grant: no verifier")
	}
	if encoded == "" {
		return Claims{}, ErrScopeMissing
	}
	ref, ok := grantRef(grant)
	if !ok || len(encoded) > MaxScopeEncodedBytes {
		return Claims{}, ErrScope
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) < scopeFixedLen+macLen {
		return Claims{}, ErrScope
	}
	payload, mac := raw[:len(raw)-macLen], raw[len(raw)-macLen:]
	matched := false
	for _, k := range v.keys {
		if hmac.Equal(signScope(k, payload), mac) {
			matched = true
		}
	}
	if !matched || payload[0] != scopeVersion || len(payload) != scopeFixedLen+int(payload[scopeFixedLen-1]) {
		return Claims{}, ErrScope
	}
	// The token must name the grant it travels with.
	if !bytes.Equal(payload[1:1+len(ref)], ref) {
		return Claims{}, ErrScope
	}
	binding := Binding{Scope: Scope(payload[scopeFixedLen-2]), Model: string(payload[scopeFixedLen:])}
	if !binding.valid() {
		return Claims{}, ErrScope
	}
	claims.Scope, claims.Model = binding.Scope, binding.Model
	return claims, nil
}

// grantRef returns the project and call id bytes of an encoded version 1
// grant: what a scope token copies to name its grant. It does not verify the
// grant; Verify does.
func grantRef(encoded string) ([]byte, bool) {
	if encoded == "" || len(encoded) > MaxEncodedBytes {
		return nil, false
	}
	grant, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(grant) != grantLen || grant[0] != version {
		return nil, false
	}
	ref := make([]byte, 0, 8+callIDLen)
	ref = append(ref, grant[9:17]...)
	return append(ref, grant[25:payloadLen]...), true
}

func signScope(key, payload []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(scopeDomain))
	mac.Write(payload)
	return mac.Sum(nil)
}
