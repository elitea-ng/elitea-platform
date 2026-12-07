package telemetry

// The default sink of the route (ADR-0058 §12, story E9.1c, issue 2698):
// every accepted report is forwarded to the deployment's own collector as
// one OTLP log record and written to the bounded recent window.
//
// FORWARD. The collector hop is internal, so it is OTLP over gRPC with mutual
// TLS (observability.Config.CollectorLogs), never HTTP. A report becomes one
// log record: event name elitea.client.error, the severity from the error
// class, the scrubbed message as the body and the scrubbed fields as
// attributes. No attribute holds the user id or an e-mail address: the
// collector pipeline is the operator's and may fan out to a vendor.
//
// The forward never blocks or fails the request. Accept puts the record on a
// bounded queue and returns; one goroutine exports in small batches with a
// timeout. A full queue, a failed export or a forwarder that has stopped
// drops the record and counts it (client_telemetry.reports.dropped, by
// reason): a report is not evidence, so nothing retries it.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	otellog "go.opentelemetry.io/otel/log"
)

// EventName is the OpenTelemetry event name of a forwarded report.
const EventName = "elitea.client.error"

// ScopeName is the instrumentation scope of the forwarded records.
const ScopeName = "elitea.client"

// The attributes of a forwarded record. The exception.* keys are the
// OpenTelemetry semantic conventions; the rest are Elitea's own.
const (
	AttrClientKind       = "elitea.client.kind"
	AttrAppVersion       = "elitea.client.app_version"
	AttrPlatform         = "elitea.client.platform"
	AttrOSVersion        = "elitea.client.os_version"
	AttrLevel            = "elitea.client.level"
	AttrRoute            = "elitea.client.route"
	AttrSupportReference = "elitea.client.support_reference"
	AttrBreadcrumbs      = "elitea.client.breadcrumbs"
	AttrExceptionType    = "exception.type"
	AttrExceptionMessage = "exception.message"
	AttrExceptionStack   = "exception.stacktrace"
)

// The forwarder's defaults.
const (
	DefaultForwardQueue   = 256
	DefaultForwardBatch   = 32
	DefaultForwardTimeout = 5 * time.Second
)

// LogExporter is the part of observability.LogsExporter the forwarder uses.
type LogExporter interface {
	Export(ctx context.Context, entries []observability.LogEntry) error
	Shutdown(ctx context.Context) error
}

// crashWords are the error-class words that make a record FATAL: the client
// went down, not one call.
var crashWords = []string{"crash", "fatal", "panic"}

// SeverityOf is the record severity of an error class: FATAL for a class
// that names a crash, ERROR otherwise.
func SeverityOf(errorClass string) otellog.Severity {
	lower := strings.ToLower(errorClass)
	for _, word := range crashWords {
		if strings.Contains(lower, word) {
			return otellog.SeverityFatal
		}
	}
	return otellog.SeverityError
}

// LogEntryOf is the log record of one accepted report. It reads the report's
// scrubbed fields and the client kind only: never the user id.
func LogEntryOf(received Received) observability.LogEntry {
	report := received.Report
	attributes := map[string]string{
		AttrClientKind:       string(received.Kind),
		AttrAppVersion:       report.AppVersion,
		AttrPlatform:         report.Platform,
		AttrLevel:            report.Level,
		AttrExceptionType:    report.ErrorClass,
		AttrExceptionMessage: report.Message,
	}
	optional := map[string]string{
		AttrOSVersion:        report.OSVersion,
		AttrRoute:            report.Route,
		AttrSupportReference: report.SupportReference,
		AttrExceptionStack:   report.Stack,
	}
	for key, value := range optional {
		if value != "" {
			attributes[key] = value
		}
	}
	if len(report.Breadcrumbs) > 0 {
		if raw, err := json.Marshal(report.Breadcrumbs); err == nil {
			attributes[AttrBreadcrumbs] = string(raw)
		}
	}
	at := received.ReceivedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return observability.LogEntry{
		EventName:  EventName,
		Time:       at,
		Severity:   SeverityOf(report.ErrorClass),
		Body:       report.Message,
		Attributes: attributes,
	}
}

// ForwarderConfig composes a Forwarder.
type ForwarderConfig struct {
	// Exporter sends the records (observability.NewLogsExporter with
	// Config.CollectorLogs in production). Required.
	Exporter LogExporter
	// QueueSize, BatchSize and Timeout: zero is the default.
	QueueSize int
	BatchSize int
	Timeout   time.Duration
}

// Forwarder is the collector half of the default sink.
type Forwarder struct {
	exporter LogExporter
	queue    chan observability.LogEntry
	batch    int
	timeout  time.Duration
	stopped  atomic.Bool
	failing  atomic.Bool
	done     chan struct{}
	stats    *sinkStats
}

// NewForwarder starts a forwarder that runs until ctx ends; it then exports
// what is queued once more and shuts the exporter down (Done is closed).
func NewForwarder(ctx context.Context, cfg ForwarderConfig) (*Forwarder, error) {
	if cfg.Exporter == nil {
		return nil, errors.New("telemetry: the forwarder needs an exporter")
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = DefaultForwardQueue
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultForwardBatch
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultForwardTimeout
	}
	f := &Forwarder{
		exporter: cfg.Exporter,
		queue:    make(chan observability.LogEntry, cfg.QueueSize),
		batch:    cfg.BatchSize,
		timeout:  cfg.Timeout,
		done:     make(chan struct{}),
		stats:    &sinkStats{},
	}
	go f.run(ctx)
	return f, nil
}

// Accept queues the report's record and returns at once; a full queue or a
// stopped forwarder drops it and counts it.
func (f *Forwarder) Accept(ctx context.Context, received Received) {
	if f == nil {
		return
	}
	if f.stopped.Load() {
		f.stats.drop(ctx, SinkDropForwardStopped, 1)
		return
	}
	select {
	case f.queue <- LogEntryOf(received):
	default:
		f.stats.drop(ctx, SinkDropForwardQueueFull, 1)
	}
}

// Done is closed once the forwarder stopped.
func (f *Forwarder) Done() <-chan struct{} { return f.done }

// Stats answers what the forwarder counted.
func (f *Forwarder) Stats() SinkStats { return f.stats.snapshot() }

func (f *Forwarder) run(ctx context.Context) {
	defer close(f.done)
	base := context.WithoutCancel(ctx)
	for {
		select {
		case <-ctx.Done():
			f.stopped.Store(true)
			if batch := f.take(nil, len(f.queue)); len(batch) > 0 {
				f.export(base, batch)
			}
			shutdownCtx, cancel := context.WithTimeout(base, f.timeout)
			_ = f.exporter.Shutdown(shutdownCtx)
			cancel()
			return
		case entry := <-f.queue:
			f.export(base, f.take([]observability.LogEntry{entry}, f.batch))
		}
	}
}

// take adds queued records to batch, without waiting, up to limit records.
func (f *Forwarder) take(batch []observability.LogEntry, limit int) []observability.LogEntry {
	for len(batch) < limit {
		select {
		case entry := <-f.queue:
			batch = append(batch, entry)
		default:
			return batch
		}
	}
	return batch
}

func (f *Forwarder) export(base context.Context, batch []observability.LogEntry) {
	ctx, cancel := context.WithTimeout(base, f.timeout)
	err := f.exporter.Export(ctx, batch)
	cancel()
	if err != nil {
		f.stats.drop(base, SinkDropForwardFailed, len(batch))
		// One line when forwarding starts failing, not one per batch. The
		// error is the transport's; it never quotes a record.
		if !f.failing.Swap(true) {
			slog.WarnContext(base, "client telemetry: the forward to the collector failed; reports are dropped and counted until it recovers",
				"err", err)
		}
		return
	}
	if f.failing.Swap(false) {
		slog.InfoContext(base, "client telemetry: the forward to the collector recovered")
	}
	f.stats.forwarded(base, len(batch))
}
