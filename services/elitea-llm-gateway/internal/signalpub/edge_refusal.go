package signalpub

// Edge identity refusals (ADR-0058 section 3, story E2.4c, issue #2362).
//
// The gateway refuses a request whose signed identity tuple does not verify
// (403 permission_error "invalid identity signature", internal/llmproxy) and
// a gRPC peer its allowlist does not admit (internal/grpcapi). No caller
// reaches the gateway directly, so each refusal is a forged or replayed
// header, a stray peer, or a misconfigured secret: one access.authn_failed
// on the volume stream, folded per reason and client key per second
// (aggregate.go).
//
// What the signal holds: the plane (gateway_http, gateway_grpc), the reason
// from a closed set, the matched route pattern (or the gRPC method) and the
// client key of the socket peer (never a forwarded header). It holds no
// project, user, tenant or execution id (on a refused tuple they are the
// caller's unverified claims), no signature value, no header text and no
// secret.
//
// No table backstop: a lost message is lost and counted
// (gateway_security_signal_publish_failed_total, and the dropped counter),
// and elitea-main raises platform.signal_dropped from the failure count
// (ADR-0058 decision 4).

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// TypeAuthnFailed is the type of an edge identity refusal.
const TypeAuthnFailed Type = "access.authn_failed"

// The planes of an edge identity refusal (the label plane:<plane>).
const (
	EdgePlaneHTTP = "gateway_http"
	EdgePlaneGRPC = "gateway_grpc"
)

// The reasons of an edge identity refusal (the label reason:<reason>): a
// closed set.
const (
	// EdgeReasonSignatureInvalid: the signature did not verify (or the
	// gateway holds no secret to verify it with).
	EdgeReasonSignatureInvalid = "signature_invalid"
	// EdgeReasonSignatureMissing: the request carried no signature.
	EdgeReasonSignatureMissing = "signature_missing"
	// EdgeReasonSchemeUnsupported: a signature of a scheme the gateway does
	// not accept, or a v1 signature next to an execution id.
	EdgeReasonSchemeUnsupported = "scheme_unsupported"
	// EdgeReasonUserUnreadable: the signature verified, and the request names
	// a user whose id is not the canonical GUID of a user.
	EdgeReasonUserUnreadable = "user_id_unreadable"
	// EdgeReasonPeerUnverified: the gRPC peer presented no verified client
	// certificate naming one workload identity.
	EdgeReasonPeerUnverified = "peer_unverified"
	// EdgeReasonPeerNotAllowed: the verified gRPC peer is not on the client
	// allowlist.
	EdgeReasonPeerNotAllowed = "peer_not_allowed"
)

// EdgeReasons is the closed set of reasons.
var EdgeReasons = []string{
	EdgeReasonSignatureInvalid, EdgeReasonSignatureMissing, EdgeReasonSchemeUnsupported,
	EdgeReasonUserUnreadable, EdgeReasonPeerUnverified, EdgeReasonPeerNotAllowed,
}

// EdgeRefusal builds the signal of one edge identity refusal: plane and
// reason from the closed sets, route the matched route pattern or gRPC
// method ("" when there is none), remoteAddr the socket peer ("host:port").
// ok is false for a plane or reason outside the sets.
func EdgeRefusal(plane, reason, route, remoteAddr string, at time.Time) (Signal, bool) {
	if (plane != EdgePlaneHTTP && plane != EdgePlaneGRPC) || !slices.Contains(EdgeReasons, reason) {
		return Signal{}, false
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return Signal{}, false
	}
	s := NewSignal(EventID(id.String()), TypeAuthnFailed, Disposition(guardrailoutcome.DispositionRejected), at)
	s.Labels = Labels{Label("plane:" + plane), Label("reason:" + reason)}
	if rt, err := ParseRouteTemplate(route); err == nil {
		s.Route = rt
	}
	if key, ok := ClientKeyOf(remoteAddr); ok {
		s.ClientKey = key
	}
	return s, true
}

// PublishEdgeRefusal builds and publishes one edge identity refusal. It
// never blocks and never fails the refusal: the signal folds into its
// bucket of the second (Publish), and a nil publisher is a no-op.
func (p *Publisher) PublishEdgeRefusal(plane, reason, route, remoteAddr string) {
	if p == nil {
		return
	}
	// The aggregator's clock: the bucket's second and the signal's time
	// come from one clock, so last_seen is never before time.
	if s, ok := EdgeRefusal(plane, reason, route, remoteAddr, p.agg.now()); ok {
		p.Publish(s)
	}
}
