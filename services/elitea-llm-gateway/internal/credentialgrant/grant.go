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
// The gateway reads three fields of the payload, without the MAC check, for
// one purpose only: to scope its per-replica credential cache. They are the
// project, the expiry and the call's binding (issue #3501: the model the call
// is for, or "no credential", or the whole project). An entry is stored only
// after elitea-main ACCEPTED the grant that fetched it, and it is served only
// to a request whose verified identity names the same project and whose grant
// names that project, the same binding, and has not expired. The payload
// never decides an authorization by itself.
package credentialgrant

import (
	"context"
	"encoding/base64"
	"strconv"
	"time"
)

// MetadataKey is the gRPC metadata key of the grant on a GatewayService call.
// It is the value of gatewaygrant.MetadataKey in elitea-main.
const MetadataKey = "x-elitea-credential-grant"

// MaxEncodedBytes bounds the grant the bridge accepts. elitea-main refuses a
// longer value too (gatewaygrant.MaxEncodedBytes).
const MaxEncodedBytes = 512

// The payload layout (gatewaygrant). Both versions start with: version (1),
// not_after unix ms (8), project (8), user (8), call id (16). Version 2 adds
// the scope (1), the model length (1) and the model. The MAC (32) ends both.
const (
	version1   = 1
	version2   = 2
	headLen    = 1 + 8 + 8 + 8 + 16
	v2FixedLen = headLen + 2
	macLen     = 32
	// grantLen is a version 1 grant.
	grantLen = headLen + macLen
	// The scopes of a version 2 grant (gatewaygrant.Scope).
	scopeProject = 1
	scopeModel   = 2
	scopeNone    = 3
)

type contextKey struct{}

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

// Scope is what the gateway reads from a grant to scope its cache. It is not
// verified: see the package comment.
type Scope struct {
	ProjectID string
	NotAfter  time.Time
	// Binding names what the grant lets elitea-main resolve: "project" (a
	// version 1 grant, or a call whose model the edge did not read), "none"
	// (a call that resolves no credential) or "model:" and the model. It
	// holds caller data: never log it.
	Binding string
}

// Cache bindings.
const (
	BindingProject = "project"
	BindingNone    = "none"
	bindingModel   = "model:"
)

// ParseScope reads the project, the expiry and the binding of a version 1
// or version 2 grant. ok is false for a value that has neither shape.
func ParseScope(grant string) (Scope, bool) {
	if grant == "" || len(grant) > MaxEncodedBytes {
		return Scope{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(grant)
	if err != nil || len(raw) < grantLen {
		return Scope{}, false
	}
	binding, ok := parseBinding(raw[:len(raw)-macLen])
	if !ok {
		return Scope{}, false
	}
	notAfter, project := bigEndian(raw[1:9]), bigEndian(raw[9:17])
	if notAfter <= 0 || project <= 0 {
		return Scope{}, false
	}
	return Scope{ProjectID: strconv.FormatInt(project, 10), NotAfter: time.UnixMilli(notAfter), Binding: binding}, true
}

// parseBinding reads the binding of a payload (the grant without its MAC).
func parseBinding(payload []byte) (string, bool) {
	switch {
	case payload[0] == version1 && len(payload) == headLen:
		return BindingProject, true
	case payload[0] != version2 || len(payload) < v2FixedLen || len(payload) != v2FixedLen+int(payload[headLen+1]):
		return "", false
	}
	model := string(payload[v2FixedLen:])
	switch payload[headLen] {
	case scopeProject:
		return BindingProject, model == ""
	case scopeNone:
		return BindingNone, model == ""
	case scopeModel:
		return bindingModel + model, model != ""
	default:
		return "", false
	}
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
