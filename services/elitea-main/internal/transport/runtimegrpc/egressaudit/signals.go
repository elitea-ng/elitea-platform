package egressaudit

// ReportSignals (ADR-0058 section 3, story E3.6): the egress proxy's
// refusals while a run is live, one signal per refusal reason per run per
// window. The proxy aggregates; this service checks the shape and hands
// each signal to the SignalIngester, which the composition root builds over
// the security signal ingester (internal/securitysignal/egresssink). This
// package does not import internal/securitysignal: it sits on an internal
// listener (internal/transport TestInternalHandlersNeverResolveTheAdministrationMode).
//
// The proxy is a trusted workload: its client certificate identity is the
// one ReportRunSummary admits, and the execution and project come from a
// run token it verified. A signal whose run is unknown (a token refusal, or
// a refusal before the token was read) names no project and carries the
// client key instead; it lands in the platform partition.

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// Bounds of one ReportSignals request.
const (
	maxSignals      = 256
	maxSignalCount  = 1 << 40
	maxClientKeyLen = 64
)

// Signal is one validated egress proxy signal.
type Signal struct {
	EventID string
	Type    refusalsignal.Type
	// Reason is one of the proxy's refusal reasons (refusalsignal.TypeOf).
	Reason string
	// Host is the refused host the client asked for; empty when it is not
	// a printable host text of at most 255 bytes (ingest applies the host
	// grammar). Port is 0 when unknown.
	Host string
	Port int
	// ExecutionID and ProjectID come from the run token the proxy verified;
	// empty and 0 for a signal whose run is unknown, which has a ClientKey.
	ExecutionID string
	ProjectID   int64
	ClientKey   string
	Count       int64
	FirstSeen   time.Time
	LastSeen    time.Time
}

// SignalIngester stores signals. It answers how many it refused one by one
// (stored nothing of them); the rest are stored. An error means nothing was
// stored and the proxy may retry: ErrSignalsUnavailable, or any other error.
type SignalIngester interface {
	IngestEgressSignals(ctx context.Context, signals []Signal) (refused int, err error)
}

// ErrSignalsUnavailable is a batch that could not be stored now (no
// deployment key yet, a database failure).
var ErrSignalsUnavailable = errors.New("egress signals cannot be stored now")

// WithSignals serves ReportSignals; without it the method answers
// Unimplemented, and the proxy drops and counts its signals.
func (s *Server) WithSignals(ingester SignalIngester) *Server {
	s.signals = ingester
	return s
}

// ReportSignals stores one batch of the proxy's refusal signals. A refused
// caller changes nothing. A malformed signal is refused alone and counted;
// a malformed request (no replica, too many signals) is InvalidArgument.
func (s *Server) ReportSignals(ctx context.Context, request *runtimev1.ReportSignalsRequestV1) (*runtimev1.ReportSignalsResponseV1, error) {
	if _, err := s.clients.Authorize(ctx); err != nil {
		return nil, err
	}
	if s.signals == nil {
		return nil, status.Error(codes.Unimplemented, "Egress signals are not served by this deployment.")
	}
	switch {
	case request == nil || !validID(request.GetReplicaId()):
		return nil, status.Error(codes.InvalidArgument, "the replica id is malformed")
	case len(request.GetSignals()) > maxSignals:
		return nil, status.Error(codes.InvalidArgument, "the request holds too many signals")
	}
	signals := make([]Signal, 0, len(request.GetSignals()))
	junk := 0
	seen := map[string]bool{}
	for _, entry := range request.GetSignals() {
		signal, ok := toSignal(entry)
		if !ok || seen[signal.EventID] {
			junk++
			continue
		}
		seen[signal.EventID] = true
		signals = append(signals, signal)
	}
	refused := 0
	if len(signals) > 0 {
		var err error
		refused, err = s.signals.IngestEgressSignals(ctx, signals)
		if err != nil {
			return nil, status.Error(codes.Unavailable, "The signals could not be stored; retry.")
		}
	}
	return &runtimev1.ReportSignalsResponseV1{
		Accepted: int32(len(signals) - refused), //nolint:gosec // at most maxSignals
		Refused:  int32(refused + junk),         //nolint:gosec // at most maxSignals
	}, nil
}

// toSignal checks one entry: a known type with a reason of that type, a
// UUID event id, a count and a window, and either a verified run (with no
// client key) or a client key (with no run).
func toSignal(e *runtimev1.EgressSignalV1) (Signal, bool) {
	id, err := uuid.Parse(e.GetEventId())
	if err != nil || id == uuid.Nil || id.String() != e.GetEventId() {
		return Signal{}, false
	}
	want, ok := refusalsignal.TypeOf(e.GetReason())
	if !ok || signalType(e.GetType()) != want {
		return Signal{}, false
	}
	if e.GetCount() < 1 || e.GetCount() > maxSignalCount || e.GetPort() > 65535 {
		return Signal{}, false
	}
	first, last := time.UnixMilli(e.GetFirstSeenUnixMs()).UTC(), time.UnixMilli(e.GetLastSeenUnixMs()).UTC()
	if e.GetFirstSeenUnixMs() <= 0 || last.Before(first) {
		return Signal{}, false
	}
	signal := Signal{
		EventID: e.GetEventId(), Type: want, Reason: e.GetReason(), Port: int(e.GetPort()),
		Count: e.GetCount(), FirstSeen: first, LastSeen: last,
	}
	if validText(e.GetHost(), maxHostBytes) {
		signal.Host = e.GetHost()
	}
	runKnown := e.GetExecutionId() != "" || e.GetProjectId() != 0
	switch {
	case runKnown && want == refusalsignal.TokenInvalid:
		// A token refusal never has a verified run.
		return Signal{}, false
	case runKnown:
		if !validID(e.GetExecutionId()) || e.GetProjectId() <= 0 || e.GetClientKey() != "" {
			return Signal{}, false
		}
		signal.ExecutionID, signal.ProjectID = e.GetExecutionId(), e.GetProjectId()
	default:
		key, ok := clientKey(e.GetClientKey())
		if !ok {
			return Signal{}, false
		}
		signal.ClientKey = key
	}
	return signal, true
}

// clientKey accepts the proxy's client key forms: an IPv4 address, or an
// IPv6 /64 prefix, in canonical text.
func clientKey(text string) (string, bool) {
	if text == "" || len(text) > maxClientKeyLen {
		return "", false
	}
	if a, err := netip.ParseAddr(text); err == nil && a.Is4() && a.String() == text {
		return text, true
	}
	if p, err := netip.ParsePrefix(text); err == nil && p.Addr().Is6() && p.Bits() == 64 && p.Masked() == p && p.String() == text {
		return text, true
	}
	return "", false
}

func signalType(t runtimev1.EgressSignalTypeV1) refusalsignal.Type {
	switch t {
	case runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED:
		return refusalsignal.HostRefused
	case runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_VOLUME_LIMIT:
		return refusalsignal.VolumeLimit
	case runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID:
		return refusalsignal.TokenInvalid
	}
	return ""
}
