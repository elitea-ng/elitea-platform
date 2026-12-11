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
// The gateway reads two fields of the payload, without the MAC check, for one
// purpose only: to scope its per-replica credential cache. An entry is stored
// only after elitea-main ACCEPTED the grant that fetched it, and it is served
// only to a request whose verified identity names the same project and whose
// grant names that project and has not expired. The payload never decides an
// authorization by itself.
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
const MaxEncodedBytes = 256

// The payload layout of version 1 (gatewaygrant): version (1), not_after
// unix ms (8), project (8), user (8), call id (16), then the MAC (32).
const (
	version1   = 1
	payloadLen = 1 + 8 + 8 + 8 + 16
	grantLen   = payloadLen + 32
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
}

// ParseScope reads the project and the expiry of a version 1 grant. ok is
// false for a value that does not have the version 1 shape.
func ParseScope(grant string) (Scope, bool) {
	if grant == "" || len(grant) > MaxEncodedBytes {
		return Scope{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(grant)
	if err != nil || len(raw) != grantLen || raw[0] != version1 {
		return Scope{}, false
	}
	notAfter, project := bigEndian(raw[1:9]), bigEndian(raw[9:17])
	if notAfter <= 0 || project <= 0 {
		return Scope{}, false
	}
	return Scope{ProjectID: strconv.FormatInt(project, 10), NotAfter: time.UnixMilli(notAfter)}, true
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
