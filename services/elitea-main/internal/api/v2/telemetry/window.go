package telemetry

// The recent window half of the default sink (ADR-0058 E9.1c): each
// accepted report is written to elitea_runtime.client_telemetry_recent
// (repos.ClientTelemetryRecent), bounded to 5 000 rows and 7 days on every
// insert. The write happens off the request, from a bounded queue and one
// goroutine (sinkQueue), so neither the insert's lock nor a slow database
// slows the route or holds a pool connection per request. A full queue, a
// stopped sink or a failed write is counted and the report dropped from the
// window.

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// The window sink's defaults.
const (
	DefaultWindowQueue   = 256
	DefaultWindowTimeout = 2 * time.Second
)

// The column bounds of shared 0347, in bytes. The route bounds a field
// before it scrubs it, and a scrubber marker can lengthen it, so the window
// entry is cut to the column again.
const (
	windowAppVersionBytes = 64
	windowPlatformBytes   = 32
	windowErrorClassBytes = 128
	windowMessageBytes    = 1024
	windowRouteBytes      = 256
)

// WindowStore is the window's store (repos.ClientTelemetryRecent).
type WindowStore interface {
	Insert(ctx context.Context, entry repos.ClientTelemetryRecentEntry) (int64, error)
}

// WindowSink writes each report to the recent window.
type WindowSink struct {
	store   WindowStore
	timeout time.Duration
	queue   *sinkQueue
	stats   *sinkStats
}

// NewWindowSink starts the window sink; it runs until ctx ends, then writes
// what is queued and closes Done. A nil store writes nothing.
func NewWindowSink(ctx context.Context, store WindowStore) *WindowSink {
	stats := &sinkStats{}
	w := &WindowSink{
		store: store, timeout: DefaultWindowTimeout, stats: stats,
		queue: newSinkQueue(DefaultWindowQueue, stats, SinkDropWindowQueueFull, SinkDropWindowStopped),
	}
	base := context.WithoutCancel(ctx)
	go w.queue.run(ctx, 1, func(batch []Received) {
		for _, received := range batch {
			w.write(base, received)
		}
	}, nil)
	return w
}

// fitColumn removes NUL bytes (Postgres text refuses them) and cuts value to
// at most limit bytes on a rune boundary.
func fitColumn(value string, limit int) string {
	value = strings.ReplaceAll(value, "\x00", "")
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

// WindowEntryOf is the window row of one report: the scrubbed fields the
// Client health card shows, fitted to their columns, and the sender's user
// id, which only the window keeps (the account delete clears it).
func WindowEntryOf(received Received) repos.ClientTelemetryRecentEntry {
	report := received.Report
	return repos.ClientTelemetryRecentEntry{
		ReceivedAt:       received.ReceivedAt,
		ClientKind:       string(received.Kind),
		AppVersion:       fitColumn(report.AppVersion, windowAppVersionBytes),
		Platform:         fitColumn(report.Platform, windowPlatformBytes),
		ErrorClass:       fitColumn(report.ErrorClass, windowErrorClassBytes),
		Message:          fitColumn(report.Message, windowMessageBytes),
		Route:            fitColumn(report.Route, windowRouteBytes),
		SupportReference: report.SupportReference,
		UserID:           received.UserID,
	}
}

// Accept queues the report and returns at once.
func (w *WindowSink) Accept(ctx context.Context, received Received) {
	if w == nil || w.store == nil {
		return
	}
	w.queue.offer(ctx, received)
}

func (w *WindowSink) write(base context.Context, received Received) {
	ctx, cancel := context.WithTimeout(base, w.timeout)
	defer cancel()
	if _, err := w.store.Insert(ctx, WindowEntryOf(received)); err != nil {
		w.stats.drop(base, SinkDropWindowFailed, 1)
		return
	}
	w.stats.windowed()
}

// Done is closed once the window sink stopped.
func (w *WindowSink) Done() <-chan struct{} { return w.queue.done }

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
	SinkDropWindowQueueFull  = "window_queue_full"
	SinkDropWindowStopped    = "window_stopped"
)

// SinkDropReasons lists every sink drop reason.
func SinkDropReasons() []string {
	return []string{SinkDropForwardQueueFull, SinkDropForwardFailed, SinkDropForwardStopped,
		SinkDropWindowFailed, SinkDropWindowQueueFull, SinkDropWindowStopped}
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
