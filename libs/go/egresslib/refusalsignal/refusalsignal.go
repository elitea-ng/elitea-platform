// Package refusalsignal is the one table from an egress proxy refusal reason
// to its security signal type (ADR-0058 section 3, story E3.6). The proxy
// uses it to aggregate and report its refusals while a run is live, and
// elitea-main uses it to accept only a reason the proxy can send, with the
// type that reason belongs to.
//
// The reasons are the proxy's fixed set (services/elitea-egress-proxy
// internal/proxy/metrics.go); the proxy's tests fail when a reason of its
// own has no row here.
package refusalsignal

// Type is a security signal type of an egress proxy refusal.
type Type string

// The three types (the security signal registry's egress.* types).
const (
	// HostRefused is any refusal other than the volume and token ones: a
	// host, a port, an address, an SNI, a malformed or unsupported request.
	HostRefused Type = "egress.host_refused"
	// VolumeLimit is a run at its byte or connection limit.
	VolumeLimit Type = "egress.volume_limit"
	// TokenInvalid is a request with a missing, invalid or expired run
	// token: the run is unknown.
	TokenInvalid Type = "egress.token_invalid"
)

// reasons maps every proxy refusal reason to its type.
var reasons = map[string]Type{
	"proxy-connection-limit": HostRefused,
	"token-missing":          TokenInvalid,
	"token-invalid":          TokenInvalid,
	"token-expired":          TokenInvalid,
	"protocol-not-supported": HostRefused,
	"bad-target":             HostRefused,
	"host-not-allowed":       HostRefused,
	"port-not-allowed":       HostRefused,
	"ip-literal-not-allowed": HostRefused,
	"resolve-failed":         HostRefused,
	"address-not-public":     HostRefused,
	"run-connection-limit":   VolumeLimit,
	"run-byte-limit":         VolumeLimit,
	"draining":               HostRefused,
	"sni-mismatch":           HostRefused,
	"sni-missing":            HostRefused,
	"not-tls":                HostRefused,
	"sni-timeout":            HostRefused,
	"client-hello-too-large": HostRefused,
	"client-hello-malformed": HostRefused,
}

// TypeOf answers the type of a refusal reason, and false for a reason that
// is not one of the proxy's.
func TypeOf(reason string) (Type, bool) {
	t, ok := reasons[reason]
	return t, ok
}

// Reasons lists every known reason (in no order), for tests.
func Reasons() []string {
	out := make([]string, 0, len(reasons))
	for r := range reasons {
		out = append(out, r)
	}
	return out
}
