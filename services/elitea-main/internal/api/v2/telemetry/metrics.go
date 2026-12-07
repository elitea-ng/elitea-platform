package telemetry

import (
	"context"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// The counters of the route (ADR-0058 E9.1b), on Main's metrics listener
// beside the other ADR-0058 families (cmd/elitea-main/testdata/
// metrics-names.txt). The only label is the reason, from a closed list
// (RefuseReasons, DropReasons): never a route, a user, a client or a value.
//
//	client_telemetry.reports.accepted   reports passed to the sink
//	client_telemetry.reports.refused    reports refused, by reason
//	client_telemetry.fields.scrubbed    fields the server scrubber changed
//	client_telemetry.fields.dropped     fields dropped, by reason
//
// The instruments are created at start (an init()-time delegate of the
// global MeterProvider, the house pattern), so the series exist from the
// first report.
var (
	acceptedCounter metric.Int64Counter
	refusedCounter  metric.Int64Counter
	scrubbedCounter metric.Int64Counter
	droppedCounter  metric.Int64Counter
)

func init() {
	meter := otel.Meter("elitea-main")
	acceptedCounter, _ = meter.Int64Counter("client_telemetry.reports.accepted",
		metric.WithDescription("Client error reports accepted by POST /api/v2/telemetry/client and passed to the sink."))
	refusedCounter, _ = meter.Int64Counter("client_telemetry.reports.refused",
		metric.WithDescription("Client error reports refused by POST /api/v2/telemetry/client, by reason."))
	scrubbedCounter, _ = meter.Int64Counter("client_telemetry.fields.scrubbed",
		metric.WithDescription("Fields of accepted client error reports that the server scrubber changed."))
	droppedCounter, _ = meter.Int64Counter("client_telemetry.fields.dropped",
		metric.WithDescription("Fields of client error reports dropped by the server's checks, by reason; the report was kept."))
}

// The reasons a report is refused: the only label of the refused counter.
const (
	RefuseUnauthenticated = "unauthenticated"
	RefuseForbidden       = "forbidden"
	RefuseRateLimited     = "rate_limited"
	RefuseTooLarge        = "too_large"
	RefuseInvalid         = "invalid"
	RefuseLevel           = "level"
)

// RefuseReasons lists every refusal reason.
func RefuseReasons() []string {
	return []string{RefuseUnauthenticated, RefuseForbidden, RefuseRateLimited, RefuseTooLarge, RefuseInvalid, RefuseLevel}
}

// Stats is a handler's own count of what it did, for tests and diagnostics;
// the OTel counters are what operators read.
type Stats struct {
	Accepted int64
	Scrubbed int64
	Refused  map[string]int64
	Dropped  map[string]int64
}

type stats struct {
	accepted atomic.Int64
	scrubbed atomic.Int64
	mu       sync.Mutex
	refused  map[string]int64
	dropped  map[string]int64
}

func (s *stats) snapshot() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Stats{Accepted: s.accepted.Load(), Scrubbed: s.scrubbed.Load(), Refused: map[string]int64{}, Dropped: map[string]int64{}}
	for k, v := range s.refused {
		out.Refused[k] = v
	}
	for k, v := range s.dropped {
		out.Dropped[k] = v
	}
	return out
}

func (s *stats) refuse(ctx context.Context, reason string) {
	s.mu.Lock()
	if s.refused == nil {
		s.refused = map[string]int64{}
	}
	s.refused[reason]++
	s.mu.Unlock()
	if refusedCounter != nil {
		refusedCounter.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
	}
}

func (s *stats) accept(ctx context.Context, out outcome) {
	s.accepted.Add(1)
	if acceptedCounter != nil {
		acceptedCounter.Add(ctx, 1)
	}
	if out.scrubbed > 0 {
		s.scrubbed.Add(int64(out.scrubbed))
		if scrubbedCounter != nil {
			scrubbedCounter.Add(ctx, int64(out.scrubbed))
		}
	}
	s.mu.Lock()
	if s.dropped == nil {
		s.dropped = map[string]int64{}
	}
	for reason, n := range out.dropped {
		s.dropped[reason] += int64(n)
	}
	s.mu.Unlock()
	for reason, n := range out.dropped {
		if droppedCounter != nil {
			droppedCounter.Add(ctx, int64(n), metric.WithAttributes(attribute.String("reason", reason)))
		}
	}
}
