package telemetry

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/cspreport"
)

// The counters of the CSP report route (ADR-0058 E9.9a), on Main's metrics
// listener. The only label is the reason, from a closed list
// (CSPRefuseReasons, CSPDropFields): never a directive, a host, a client or
// a value.
//
//	client_telemetry.csp_reports.accepted        reports turned into a signal
//	client_telemetry.csp_reports.refused         reports refused, by reason
//	client_telemetry.csp_reports.fields_dropped  fields that failed their check, by field
var (
	cspAcceptedCounter metric.Int64Counter
	cspRefusedCounter  metric.Int64Counter
	cspDroppedCounter  metric.Int64Counter
)

func init() {
	meter := otel.Meter("elitea-main")
	cspAcceptedCounter, _ = meter.Int64Counter("client_telemetry.csp_reports.accepted",
		metric.WithDescription("Content security policy reports turned into a device.csp_violation signal."))
	cspRefusedCounter, _ = meter.Int64Counter("client_telemetry.csp_reports.refused",
		metric.WithDescription("Content security policy reports refused by POST /api/v2/telemetry/csp, by reason; the answer is still 204."))
	cspDroppedCounter, _ = meter.Int64Counter("client_telemetry.csp_reports.fields_dropped",
		metric.WithDescription("Fields of content security policy reports that failed their grammar, by field; the signal was kept without them."))
}

// The reasons a CSP report is refused.
const (
	CSPRefuseMediaType = "media_type"
	CSPRefuseTooLarge  = "too_large"
	CSPRefuseMalformed = "malformed"
	CSPRefuseRouteCap  = "route_cap"
	CSPRefuseKeyCap    = "key_cap"
)

// CSPRefuseReasons lists every refusal reason.
func CSPRefuseReasons() []string {
	return []string{CSPRefuseMediaType, CSPRefuseTooLarge, CSPRefuseMalformed, CSPRefuseKeyCap, CSPRefuseRouteCap}
}

// The fields a CSP report can drop.
const (
	CSPFieldDirective   = cspreport.FieldDirective
	CSPFieldBlockedHost = cspreport.FieldBlockedHost
)

// CSPDropFields lists every field the dropped counter names.
func CSPDropFields() []string { return []string{CSPFieldDirective, CSPFieldBlockedHost} }

// CSPStats is the handler's own count, for tests and diagnostics.
type CSPStats struct {
	Accepted int64
	Refused  map[string]int64
	Dropped  map[string]int64
}

type cspStats struct {
	mu       sync.Mutex
	accepted int64
	refused  map[string]int64
	dropped  map[string]int64
}

func (s *cspStats) snapshot() CSPStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := CSPStats{Accepted: s.accepted, Refused: map[string]int64{}, Dropped: map[string]int64{}}
	for k, v := range s.refused {
		out.Refused[k] = v
	}
	for k, v := range s.dropped {
		out.Dropped[k] = v
	}
	return out
}

func (s *cspStats) refuse(ctx context.Context, reason string) {
	s.mu.Lock()
	if s.refused == nil {
		s.refused = map[string]int64{}
	}
	s.refused[reason]++
	s.mu.Unlock()
	if cspRefusedCounter != nil {
		cspRefusedCounter.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
	}
}

func (s *cspStats) accept(ctx context.Context, dropped []string) {
	s.mu.Lock()
	s.accepted++
	if s.dropped == nil {
		s.dropped = map[string]int64{}
	}
	for _, field := range dropped {
		s.dropped[field]++
	}
	s.mu.Unlock()
	if cspAcceptedCounter != nil {
		cspAcceptedCounter.Add(ctx, 1)
	}
	for _, field := range dropped {
		if cspDroppedCounter != nil {
			cspDroppedCounter.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", field)))
		}
	}
}
