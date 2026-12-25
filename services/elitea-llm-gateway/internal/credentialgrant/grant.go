// Package credentialgrant carries the credential grant of one GatewayService
// call from the gRPC bridge to the code that resolves provider and guardrail
// secrets (issue #2974).
//
// elitea-main mints the grant and attaches it to every GatewayService call as
// the metadata x-elitea-credential-grant (services/elitea-main/internal/
// gatewaygrant). The gateway does not hold the grant key and does not verify
// the MAC. It forwards the value byte for byte to elitea-main's
// ProviderCredentialService, which verifies it and resolves only what a call
// of the grant's project may use.
//
// elitea-main also attaches the call's scope token (issue #3501) as the
// metadata x-elitea-credential-scope: the model the call is for, "no
// credential", or the whole project, bound to the grant. The gateway forwards
// it in the request's grant_scope field, and elitea-main verifies it.
//
// The project and the user of a grant are the 16 bytes of their GUIDs, and
// the project of a scope token is too, so both are version 3 (ADR-0068). A
// grant of version 1 or 2 held the user as a number and is refused, and so is
// a scope token of version 1 or 2.
//
// The gateway reads two fields of the grant payload and the binding of the
// scope token, without the MAC check, for one purpose only: to scope its
// per-replica credential cache. An entry is stored
// only after elitea-main ACCEPTED the grant that fetched it, and it is served
// only to a request whose verified identity names the same project and whose
// grant names that project and has not expired. The payload never decides an
// authorization by itself.
package credentialgrant

import (
	"context"
	"encoding/base64"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// MetadataKey is the gRPC metadata key of the grant on a GatewayService call.
// It is the value of gatewaygrant.MetadataKey in elitea-main.
const MetadataKey = "x-elitea-credential-grant"

// ScopeMetadataKey is the gRPC metadata key of the scope token. It is the
// value of gatewaygrant.ScopeMetadataKey in elitea-main.
const ScopeMetadataKey = "x-elitea-credential-scope"

// MaxScopeEncodedBytes bounds the scope token the bridge accepts
// (gatewaygrant.MaxScopeEncodedBytes).
const MaxScopeEncodedBytes = 512

// MaxEncodedBytes bounds the grant the bridge accepts. elitea-main refuses a
// longer value too (gatewaygrant.MaxEncodedBytes).
const MaxEncodedBytes = 256

// The payload layout of version 3 (gatewaygrant): version (1), not_after
// unix ms (8), project GUID bytes (16), user GUID bytes (16, all zero for a
// call with no user), call id (16), then the MAC (32).
const (
	version3    = 3
	payloadLen  = 1 + 8 + 16 + 16 + 16
	grantLen    = payloadLen + 32
	projectFrom = 9
	projectTo   = projectFrom + 16
	callIDFrom  = projectTo + 16
	callIDTo    = callIDFrom + 16
)

type contextKey struct{}

type scopeContextKey struct{}

// WithGrant returns ctx with the grant of the call. An empty grant returns ctx
// unchanged.
func WithGrant(ctx context.Context, grant string) context.Context {
	if grant == "" {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, grant)
}

// FromContext returns the grant of the call on ctx, or "".
func FromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	grant, _ := ctx.Value(contextKey{}).(string)
	return grant
}

// WithScopeToken returns ctx with the scope token of the call. An empty
// token returns ctx unchanged.
func WithScopeToken(ctx context.Context, token string) context.Context {
	if token == "" {
		return ctx
	}
	return context.WithValue(ctx, scopeContextKey{}, token)
}

// ScopeTokenFromContext returns the scope token of the call on ctx, or "".
func ScopeTokenFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	token, _ := ctx.Value(scopeContextKey{}).(string)
	return token
}

// Cache bindings (Scope.Binding).
const (
	// BindingProject is a call without a scope token, or with a project
	// scope.
	BindingProject = "project"
	// BindingNone is a call that resolves no credential.
	BindingNone = "none"
	// BindingModelPrefix prefixes the model of a model-scoped call.
	BindingModelPrefix = "model:"
)

// The scope token layout (gatewaygrant scope.go), version 3: version (1),
// project GUID bytes (16), call id (16), scope (1), model length (1), model,
// then the MAC (32).
const (
	scopeVersion  = 3
	scopeFixedLen = 1 + 16 + 16 + 1 + 1
	scopeMACLen   = 32
	scopeProject  = 1
	scopeModel    = 2
	scopeNone     = 3
)

// ParseBinding reads the binding of the scope token of the grant, for the
// cache key. An empty token is BindingProject. ok is false for a token that
// does not have the version 3 shape, or names another grant: the gateway
// then refuses the call rather than cache under a binding it cannot read.
func ParseBinding(grant, token string) (string, bool) {
	if token == "" {
		return BindingProject, true
	}
	if len(token) > MaxScopeEncodedBytes {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) < scopeFixedLen+scopeMACLen {
		return "", false
	}
	payload := raw[:len(raw)-scopeMACLen]
	if payload[0] != scopeVersion || len(payload) != scopeFixedLen+int(payload[34]) {
		return "", false
	}
	// The token must name the grant it travels with.
	g, err := base64.RawURLEncoding.Strict().DecodeString(grant)
	if err != nil || len(g) != grantLen || string(g[projectFrom:projectTo]) != string(payload[1:17]) || string(g[callIDFrom:callIDTo]) != string(payload[17:33]) {
		return "", false
	}
	model := string(payload[scopeFixedLen:])
	switch payload[33] {
	case scopeProject:
		return BindingProject, model == ""
	case scopeNone:
		return BindingNone, model == ""
	case scopeModel:
		return BindingModelPrefix + model, model != ""
	default:
		return "", false
	}
}

// Scope is what the gateway reads from a grant to scope its cache. It is not
// verified: see the package comment.
type Scope struct {
	ProjectID string
	NotAfter  time.Time
	// Binding is ParseBinding's answer for the call's scope token. It holds
	// caller data: never log it.
	Binding string
}

// ParseScope reads the project and the expiry of a version 3 grant. ok is
// false for any other shape, an old version 1 grant included, an expiry that
// is not positive and the nil GUID.
func ParseScope(grant string) (Scope, bool) {
	if grant == "" || len(grant) > MaxEncodedBytes {
		return Scope{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(grant)
	if err != nil || len(raw) != grantLen || raw[0] != version3 {
		return Scope{}, false
	}
	notAfter := bigEndian(raw[1:9])
	var bytes [16]byte
	copy(bytes[:], raw[projectFrom:projectTo])
	project := objectids.ProjectID(bytes)
	if notAfter <= 0 || !project.Valid() {
		return Scope{}, false
	}
	return Scope{ProjectID: project.String(), NotAfter: time.UnixMilli(notAfter)}, true
}

// bigEndian reads 8 bytes as a signed big-endian integer. A value with the
// top bit set is negative, which ParseScope refuses.
func bigEndian(b []byte) int64 {
	var v int64
	for _, c := range b {
		v = v<<8 | int64(c)
	}
	return v
}
