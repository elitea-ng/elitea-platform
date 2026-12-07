package egressaudit

// ReportSignals (ADR-0058 section 3, story E3.6): the egress proxy's
// refusals while a run is live, one signal per policy refusal reason per run
// per window. The proxy aggregates; internal/egresssignal decodes, and the
// store the composition root sets (internal/securitysignal/egresssink)
// ingests. This package does not import internal/securitysignal: it sits on
// an internal listener (internal/transport
// TestInternalHandlersNeverResolveTheAdministrationMode).

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/egresssignal"
)

// WithSignals serves ReportSignals; without it the method answers
// Unimplemented, and the proxy drops and counts its signals.
func (s *Server) WithSignals(store egresssignal.Store) *Server {
	s.signals = store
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
	signals, junk, err := egresssignal.Decode(request)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	refused := 0
	if len(signals) > 0 {
		refused, err = s.signals.IngestEgressSignals(ctx, signals)
		if err != nil {
			return nil, status.Error(codes.Unavailable, "The signals could not be stored; retry.")
		}
	}
	return &runtimev1.ReportSignalsResponseV1{
		Accepted: int32(len(signals) - refused), //nolint:gosec // at most egresssignal.MaxSignals
		Refused:  int32(refused + junk),         //nolint:gosec // at most egresssignal.MaxSignals
	}, nil
}
