// Package refusalsignal is the one table from an egress proxy refusal reason
// to its security signal type (ADR-0058 section 3, story E3.6). The proxy
// uses it to aggregate and report its refusals while a run is live, and
// elitea-main uses it to accept only a reason the proxy can send, with the
// type that reason belongs to.
//
// The reasons are the proxy's fixed set (services/elitea-egress-proxy
// internal/proxy/metrics.go); the proxy's tests fail when a reason of its
// own is neither a row here nor in Unsignalled.
//
// Only POLICY refusals are signals. The proxy shutting down (draining) and
// the proxy at its connection capacity (proxy-connection-limit) refuse
// nothing about the request: a rolling deploy or a busy replica would raise
// a burst of signals that mean nothing. Both stay visible in the proxy's
// egress_proxy_refusals_total.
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
	"sni-mismatch":           HostRefused,
	"sni-missing":            HostRefused,
	"not-tls":                HostRefused,
	"sni-timeout":            HostRefused,
	"client-hello-too-large": HostRefused,
	"client-hello-malformed": HostRefused,
}

// Unsignalled are the proxy's refusal reasons that raise no signal.
var Unsignalled = []string{"draining", "proxy-connection-limit"}

// TypeOf answers the type of a refusal reason, and false for a reason that
// raises no signal (Unsignalled, or not one of the proxy's).
func TypeOf(reason string) (Type, bool) {
	t, ok := reasons[reason]
	return t, ok
}

// Reasons lists every reason that raises a signal (in no order), for tests.
func Reasons() []string {
	out := make([]string, 0, len(reasons))
	for r := range reasons {
		out = append(out, r)
	}
	return out
}

// MaxIDBytes bounds an execution or replica id on the wire.
const MaxIDBytes = 128

// ValidID is the id grammar elitea-main accepts for an execution or replica
// id in a signal: 1 to MaxIDBytes of [A-Za-z0-9._:-]. The proxy checks it
// before it aggregates, so it never sends a signal Main would refuse.
func ValidID(id string) bool {
	if id == "" || len(id) > MaxIDBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}
