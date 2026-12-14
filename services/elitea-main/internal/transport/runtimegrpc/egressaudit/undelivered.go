package egressaudit

// ReportUndeliveredSignals (ADR-0058 section 3, issue #3648): per signal
// type, the cumulative count of refusal signals one proxy process could not
// deliver. internal/egresssignal decodes; the store the composition root
// sets (internal/securitysignal/egresssink) raises platform.signal_dropped.

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/egresssignal"
)

// WithUndelivered serves ReportUndeliveredSignals; without it the method
// answers Unimplemented, and the proxy keeps the count on its gauge only.
func (s *Server) WithUndelivered(store egresssignal.UndeliveredStore) *Server {
	s.undelivered = store
	return s
}

// ReportUndeliveredSignals records one process's undelivered counts. A
// refused caller changes nothing; a malformed report is InvalidArgument; a
// report that could not be recorded is Unavailable, and the proxy sends it
// again.
func (s *Server) ReportUndeliveredSignals(ctx context.Context, request *runtimev1.ReportUndeliveredSignalsRequestV1) (*runtimev1.ReportUndeliveredSignalsResponseV1, error) {
	if _, err := s.clients.Authorize(ctx); err != nil {
		return nil, err
	}
	if s.undelivered == nil {
		return nil, status.Error(codes.Unimplemented, "Undelivered egress signals are not served by this deployment.")
	}
	report, err := egresssignal.DecodeUndelivered(request)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.undelivered.RecordUndelivered(ctx, report); err != nil {
		return nil, status.Error(codes.Unavailable, "The undelivered signal counts could not be stored; retry.")
	}
	return &runtimev1.ReportUndeliveredSignalsResponseV1{}, nil
}
