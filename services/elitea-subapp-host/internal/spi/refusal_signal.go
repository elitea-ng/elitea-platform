package spi

// Refusal signals (ADR-0058 E2.4d, #2363).
//
// The host refuses a call in two places: the listener's authorisation (no
// verified client certificate, or a certificate the allowlist does not name)
// and the provider service's identity check (no identity signature, or one
// that does not verify). Each refusal is offered to a RefusalReporter as one
// access.authn_failed, disposition rejected, with:
//
//   - labels reason:<one of the four reasons below> and rpc:<the gRPC full
//     method the routing chose, never request text>;
//   - the client key: the peer's address (an IPv4 address or the IPv6 /64),
//     never the certificate, the signature or any metadata value;
//   - no project and no person: a refused caller's claims are not verified,
//     so the signal places nothing.
//
// The reporter is securitysignalclient.Aggregator in front of a Client: it
// folds a flood per second and prefix in a fixed table and never blocks, so
// a refused call answers exactly as it did without it, as fast.

import (
	"context"
	"net"
	"net/netip"

	"google.golang.org/grpc"
	"google.golang.org/grpc/peer"

	"github.com/elitea-ng/elitea-platform/libs/go/securitysignalclient"
)

// The refusal reasons the host reports.
const (
	RefusalIdentitySignatureMissing = "identity_signature_missing"
	RefusalIdentitySignatureInvalid = "identity_signature_invalid"
	RefusalPeerUnverified           = "peer_unverified"
	RefusalPeerNotAllowed           = "peer_not_allowed"
)

const (
	refusalType        = "access.authn_failed"
	refusalDisposition = "rejected"
	// maxMethodLabel keeps rpc:<method> within the service's label bound.
	maxMethodLabel = 120
)

// RefusalReporter takes one refusal signal and never blocks
// (*securitysignalclient.Aggregator).
type RefusalReporter interface {
	Offer(securitysignalclient.Signal)
}

// WithRefusalReporter reports every refused call to r (refusal_signal.go).
// Without one the host refuses as before and reports nothing. A runner that
// reports refusals of its own (RefusalAware: the DeepWiki runner's clone
// destination check, ADR-0058 E3.5c) is handed the same reporter.
func WithRefusalReporter(r RefusalReporter) Option {
	return func(s *Server) { s.refusals = r }
}

// RefusalAware is a runner that reports refusals of its own: it is handed
// the server's reporter once, by NewServer, when one is configured.
type RefusalAware interface{ AttachRefusalReporter(RefusalReporter) }

// reportRefusal offers one refusal of the call behind ctx; nothing for a nil
// reporter.
func reportRefusal(ctx context.Context, r RefusalReporter, fullMethod, reason string) {
	if r == nil {
		return
	}
	r.Offer(securitysignalclient.Signal{
		Type: refusalType, Disposition: refusalDisposition,
		Labels:    []string{"reason:" + reason, "rpc:" + methodLabel(fullMethod)},
		ClientKey: peerClientKey(ctx),
	})
}

// methodLabel is the full method when it is a plain gRPC method name within
// the bound, else "unknown" (the label grammar admits nothing else).
func methodLabel(m string) string {
	if m == "" || len(m) > maxMethodLabel {
		return "unknown"
	}
	for i := 0; i < len(m); i++ {
		if !methodByte(m[i]) {
			return "unknown"
		}
	}
	return m
}

func methodByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '/' || c == '_'
}

// peerClientKey is the client key of the connection's remote address, "" when
// it has none.
func peerClientKey(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return ""
	}
	var address netip.Addr
	switch a := p.Addr.(type) {
	case *net.TCPAddr:
		address, _ = netip.AddrFromSlice(a.IP)
	default:
		if ap, err := netip.ParseAddrPort(a.String()); err == nil {
			address = ap.Addr()
		}
	}
	return securitysignalclient.ClientKeyOf(address)
}

// methodOf is the full method of the call behind ctx, "" outside a call.
func methodOf(ctx context.Context) string {
	m, _ := grpc.Method(ctx)
	return m
}
