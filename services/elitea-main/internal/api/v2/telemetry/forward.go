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
// The forward never blocks or fails the request. Accept puts the report on a
// bounded queue and returns (sinkQueue, queue.go); one goroutine exports in
// small batches with a timeout. A full queue, a failed export or a
// forwarder that has stopped drops the report and counts it
// (client_telemetry.reports.dropped, by reason): a report is not evidence,
// so nothing retries it.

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
	queue    *sinkQueue
	timeout  time.Duration
	failing  atomic.Bool
	stats    *sinkStats
}

// NewForwarder starts a forwarder that runs until ctx ends. It then stops
// accepting (a later report is dropped as forward_stopped), exports every
// queued report, shuts the exporter down and closes Done. The caller
// cancels ctx only after the HTTP server drained, and waits on Done.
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
	stats := &sinkStats{}
	f := &Forwarder{
		exporter: cfg.Exporter,
		queue:    newSinkQueue(cfg.QueueSize, stats, SinkDropForwardQueueFull, SinkDropForwardStopped),
		timeout:  cfg.Timeout,
		stats:    stats,
	}
	base := context.WithoutCancel(ctx)
	go f.queue.run(ctx, cfg.BatchSize,
		func(batch []Received) { f.export(base, batch) },
		func() {
			shutdownCtx, cancel := context.WithTimeout(base, f.timeout)
			_ = f.exporter.Shutdown(shutdownCtx)
			cancel()
		})
	return f, nil
}

// Accept queues the report and returns at once; a full queue or a stopped
// forwarder drops it and counts it.
func (f *Forwarder) Accept(ctx context.Context, received Received) {
	if f == nil {
		return
	}
	f.queue.offer(ctx, received)
}

// Done is closed once the forwarder stopped.
func (f *Forwarder) Done() <-chan struct{} { return f.queue.done }

// Stats answers what the forwarder counted.
func (f *Forwarder) Stats() SinkStats { return f.stats.snapshot() }

func (f *Forwarder) export(base context.Context, batch []Received) {
	entries := make([]observability.LogEntry, len(batch))
	for i, received := range batch {
		entries[i] = LogEntryOf(received)
	}
	ctx, cancel := context.WithTimeout(base, f.timeout)
	err := f.exporter.Export(ctx, entries)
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
