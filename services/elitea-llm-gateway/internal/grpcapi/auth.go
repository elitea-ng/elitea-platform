package grpcapi

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// errNoIdentity is a peer certificate that names no single workload identity.
var errNoIdentity = errors.New("the client certificate names no single workload identity")

// Allowlist is the set of workload identities admitted to GatewayService.
// Identities are spelled as elitea-main's internal/auth/workloadidentity
// spells them: "dns:<name>" for a certificate with exactly one DNS SAN, or the
// spiffe:// URI of a certificate with exactly one URI SAN.
type Allowlist struct {
	identities map[string]struct{}
	// signals receives each refusal as an edge identity refusal (ADR-0058
	// E2.4c, #2362); nil publishes nothing.
	signals *signalpub.Publisher
}

// WithSignals returns the allowlist publishing each refusal it answers
// (Unauthenticated: peer_unverified; PermissionDenied: peer_not_allowed) as
// an access.authn_failed, folded per reason and client key per second on the
// volume stream. The publish never blocks and never changes the answer.
func (a Allowlist) WithSignals(p *signalpub.Publisher) Allowlist {
	a.signals = p
	return a
}

// ParseAllowlist parses a comma-separated identity list (GATEWAY_GRPC_CLIENTS).
// A list that admits nobody is an error: a listener nobody may call is a
// configuration mistake, not a closed door.
func ParseAllowlist(raw string) (Allowlist, error) {
	identities := map[string]struct{}{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !validIdentity(entry) {
			return Allowlist{}, fmt.Errorf("client %q is not a dns: or spiffe:// identity", entry)
		}
		identities[entry] = struct{}{}
	}
	if len(identities) == 0 {
		return Allowlist{}, errors.New("at least one client identity is required")
	}
	return Allowlist{identities: identities}, nil
}

func validIdentity(value string) bool {
	if len(value) > 512 || strings.ContainsAny(value, " \t\r\n\x00") {
		return false
	}
	if name, ok := strings.CutPrefix(value, "dns:"); ok {
		return name != ""
	}
	rest, ok := strings.CutPrefix(value, "spiffe://")
	return ok && strings.Contains(rest, "/") && !strings.HasPrefix(rest, "/")
}

// authorize admits the verified peer of ctx when its identity is listed.
// method is the called method (its route in a refusal's signal). Every
// refusal it answers goes through refused, which publishes its signal.
func (a Allowlist) authorize(ctx context.Context, method string) error {
	identity, err := verifiedPeerIdentity(ctx)
	if err != nil {
		a.refused(ctx, signalpub.EdgeReasonPeerUnverified, method)
		return gatewaycodes.Refusal{
			GRPCCode:  codes.Unauthenticated,
			ErrorCode: gatewaycodes.CodeUnauthenticated,
			Reason:    gatewaycodes.ReasonClientCertRequired,
			Provider:  gatewaycodes.ProviderGateway,
			Message:   "A verified client certificate is required.",
		}.GRPCStatus("").Err()
	}
	if _, ok := a.identities[identity]; !ok {
		a.refused(ctx, signalpub.EdgeReasonPeerNotAllowed, method)
		return gatewaycodes.Refusal{
			GRPCCode:  codes.PermissionDenied,
			ErrorCode: gatewaycodes.CodeForbidden,
			Reason:    gatewaycodes.ReasonClientNotAllowed,
			Provider:  gatewaycodes.ProviderGateway,
			Message:   "This client may not call this service.",
		}.GRPCStatus("").Err()
	}
	return nil
}

// refused publishes the signal of one refusal: the reason, the method and
// the client key of the socket peer. It holds no certificate or identity
// text.
func (a Allowlist) refused(ctx context.Context, reason, method string) {
	if a.signals == nil {
		return
	}
	remote := ""
	if info, ok := peer.FromContext(ctx); ok && info != nil && info.Addr != nil {
		remote = info.Addr.String()
	}
	a.signals.PublishEdgeRefusal(signalpub.EdgePlaneGRPC, reason, method, remote)
}

// UnaryInterceptor and StreamInterceptor run authorize before any handler.
func (a Allowlist) UnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		method := ""
		if info != nil {
			method = info.FullMethod
		}
		if err := a.authorize(ctx, method); err != nil {
			return nil, err
		}
		return handler(ctx, request)
	}
}

func (a Allowlist) StreamInterceptor() grpc.StreamServerInterceptor {
	return func(server any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		method := ""
		if info != nil {
			method = info.FullMethod
		}
		if err := a.authorize(stream.Context(), method); err != nil {
			return err
		}
		return handler(server, stream)
	}
}

// verifiedPeerIdentity is the workload identity of the verified mTLS peer.
func verifiedPeerIdentity(ctx context.Context) (string, error) {
	info, ok := peer.FromContext(ctx)
	if !ok || info == nil || info.AuthInfo == nil {
		return "", errNoIdentity
	}
	var state credentials.TLSInfo
	switch tlsInfo := info.AuthInfo.(type) {
	case credentials.TLSInfo:
		state = tlsInfo
	case *credentials.TLSInfo:
		if tlsInfo == nil {
			return "", errNoIdentity
		}
		state = *tlsInfo
	default:
		return "", errNoIdentity
	}
	if len(state.State.VerifiedChains) == 0 || len(state.State.VerifiedChains[0]) == 0 {
		return "", errNoIdentity
	}
	return certificateIdentity(state.State.VerifiedChains[0][0])
}

// certificateIdentity is elitea-main's workloadidentity.Certificate rule:
// exactly one SPIFFE URI SAN or exactly one DNS SAN, never the common name.
func certificateIdentity(cert *x509.Certificate) (string, error) {
	if cert == nil || len(cert.EmailAddresses) != 0 || len(cert.IPAddresses) != 0 {
		return "", errNoIdentity
	}
	if len(cert.URIs) == 1 && len(cert.DNSNames) == 0 {
		u := cert.URIs[0]
		if u == nil || u.Scheme != "spiffe" || u.Host == "" || u.Path == "" || u.Path == "/" ||
			u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.RawPath != "" {
			return "", errNoIdentity
		}
		canonical := u.String()
		if len(canonical) > 512 || strings.ContainsAny(canonical, "\r\n\x00") {
			return "", errNoIdentity
		}
		return canonical, nil
	}
	if len(cert.URIs) == 0 && len(cert.DNSNames) == 1 {
		name := strings.ToLower(strings.TrimSuffix(cert.DNSNames[0], "."))
		if name == "" || strings.ContainsAny(name, "*\r\n\x00") || net.ParseIP(name) != nil || cert.VerifyHostname(name) != nil {
			return "", errNoIdentity
		}
		for _, c := range name {
			if c > 0x7f {
				return "", errNoIdentity
			}
		}
		return "dns:" + name, nil
	}
	return "", errNoIdentity
}
