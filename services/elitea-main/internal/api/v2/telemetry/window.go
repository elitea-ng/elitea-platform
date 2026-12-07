package telemetry

// The recent window half of the default sink (ADR-0058 E9.1c): each
// accepted report is written to elitea_runtime.client_telemetry_recent
// (repos.ClientTelemetryRecent), bounded to 5 000 rows and 7 days on every
// insert. A failed write never fails the request: it is counted and the
// report goes on to the other sinks.

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// DefaultWindowTimeout bounds one window write.
const DefaultWindowTimeout = 2 * time.Second

// WindowStore is the window's store (repos.ClientTelemetryRecent).
type WindowStore interface {
	Insert(ctx context.Context, entry repos.ClientTelemetryRecentEntry) (int64, error)
}

// WindowSink writes each report to the recent window.
type WindowSink struct {
	store   WindowStore
	timeout time.Duration
	stats   *sinkStats
}

// NewWindowSink builds the window sink.
func NewWindowSink(store WindowStore) *WindowSink {
	return &WindowSink{store: store, timeout: DefaultWindowTimeout, stats: &sinkStats{}}
}

// WindowEntryOf is the window row of one report: the scrubbed fields the
// Client health card shows and the sender's user id, which only the window
// keeps (the account delete clears it).
func WindowEntryOf(received Received) repos.ClientTelemetryRecentEntry {
	report := received.Report
	return repos.ClientTelemetryRecentEntry{
		ReceivedAt:       received.ReceivedAt,
		ClientKind:       string(received.Kind),
		AppVersion:       report.AppVersion,
		Platform:         report.Platform,
		ErrorClass:       report.ErrorClass,
		Message:          report.Message,
		Route:            report.Route,
		SupportReference: report.SupportReference,
		UserID:           received.UserID,
	}
}

// Accept writes the report; a failure is counted and dropped. The write
// outlives a caller that went away (the request's cancellation is not the
// write's), within its own timeout.
func (w *WindowSink) Accept(ctx context.Context, received Received) {
	if w == nil || w.store == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.timeout)
	defer cancel()
	if _, err := w.store.Insert(writeCtx, WindowEntryOf(received)); err != nil {
		w.stats.drop(ctx, SinkDropWindowFailed, 1)
		return
	}
	w.stats.windowed()
}

// Stats answers what the window sink counted.
func (w *WindowSink) Stats() SinkStats { return w.stats.snapshot() }

// Sinks hands each report to every sink in order; a nil sink is skipped.
type Sinks []Sink

// Accept calls each sink.
func (s Sinks) Accept(ctx context.Context, received Received) {
	for _, sink := range s {
		if sink != nil {
			sink.Accept(ctx, received)
		}
	}
}

// The reasons a sink drops an accepted report: the only label of
// client_telemetry.reports.dropped.
const (
	SinkDropForwardQueueFull = "forward_queue_full"
	SinkDropForwardFailed    = "forward_failed"
	SinkDropForwardStopped   = "forward_stopped"
	SinkDropWindowFailed     = "window_failed"
)

// SinkDropReasons lists every sink drop reason.
func SinkDropReasons() []string {
	return []string{SinkDropForwardQueueFull, SinkDropForwardFailed, SinkDropForwardStopped, SinkDropWindowFailed}
}

// The sink counters, beside the route's (metrics.go):
//
//	client_telemetry.reports.forwarded   records the collector accepted
//	client_telemetry.reports.dropped     reports a sink dropped, by reason
var (
	forwardedCounter   metric.Int64Counter
	sinkDroppedCounter metric.Int64Counter
)

func init() {
	meter := otel.Meter("elitea-main")
	forwardedCounter, _ = meter.Int64Counter("client_telemetry.reports.forwarded",
		metric.WithDescription("Client error reports the telemetry collector accepted as OTLP log records."))
	sinkDroppedCounter, _ = meter.Int64Counter("client_telemetry.reports.dropped",
		metric.WithDescription("Accepted client error reports a sink dropped (the forward to the collector or the recent window), by reason; the request still succeeded."))
}

// SinkStats is a sink's own count, for tests and diagnostics.
type SinkStats struct {
	Forwarded int64
	Windowed  int64
	Dropped   map[string]int64
}

type sinkStats struct {
	forwardedN atomic.Int64
	windowedN  atomic.Int64
	mu         sync.Mutex
	dropped    map[string]int64
}

func (s *sinkStats) snapshot() SinkStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := SinkStats{Forwarded: s.forwardedN.Load(), Windowed: s.windowedN.Load(), Dropped: map[string]int64{}}
	for k, v := range s.dropped {
		out.Dropped[k] = v
	}
	return out
}

func (s *sinkStats) drop(ctx context.Context, reason string, n int) {
	s.mu.Lock()
	if s.dropped == nil {
		s.dropped = map[string]int64{}
	}
	s.dropped[reason] += int64(n)
	s.mu.Unlock()
	if sinkDroppedCounter != nil {
		sinkDroppedCounter.Add(ctx, int64(n), metric.WithAttributes(attribute.String("reason", reason)))
	}
}

func (s *sinkStats) forwarded(ctx context.Context, n int) {
	s.forwardedN.Add(int64(n))
	if forwardedCounter != nil {
		forwardedCounter.Add(ctx, int64(n))
	}
}

func (s *sinkStats) windowed() { s.windowedN.Add(1) }
