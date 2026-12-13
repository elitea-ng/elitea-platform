package auditexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	otellog "go.opentelemetry.io/otel/log"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

// LogsExporter is the slice of observability.LogsExporter the sink uses.
type LogsExporter interface {
	Export(ctx context.Context, entries []observability.LogEntry) error
}

// EventName is the OpenTelemetry event name of every exported record.
const EventName = "elitea.audit.event"

// OTLPSink sends events as OTLP log records: the whole envelope as the JSON
// body, and the fields a SIEM filters on as flat attributes.
type OTLPSink struct{ exporter LogsExporter }

// NewOTLPSink wraps an OTLP logs exporter.
func NewOTLPSink(exporter LogsExporter) (*OTLPSink, error) {
	if exporter == nil {
		return nil, fmt.Errorf("otlp sink needs an exporter")
	}
	return &OTLPSink{exporter: exporter}, nil
}

// Name is the sink's configuration name.
func (*OTLPSink) Name() string { return "otlp" }

// Send exports the events as one OTLP request. Every failure is transient: an
// OTLP receiver that answers 400 is a configuration problem, not a bad event.
// A refused credential (HTTP 401 or 403, gRPC Unauthenticated or
// PermissionDenied) is a transient failure that pauses the sink (E4.16):
// an HTTP status is reported as a *ReceiverStatusError, a gRPC status as
// the exporter's own status error (ClassifyFailure reads both).
func (s *OTLPSink) Send(ctx context.Context, events []Event) error {
	entries := make([]observability.LogEntry, 0, len(events))
	for _, e := range events {
		body, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("encode event %s: %w", e.EventID, err)
		}
		at, err := time.Parse(time.RFC3339Nano, e.Time)
		if err != nil {
			at = time.Now()
		}
		severity := otlpSeverity(e)
		attrs := map[string]string{
			"elitea.audit.schema":     e.Schema,
			"elitea.audit.event_id":   e.EventID,
			"elitea.audit.source":     string(e.Source),
			"elitea.audit.event_type": e.EventType,
			"elitea.audit.action":     e.Action,
			"elitea.audit.outcome":    e.Outcome,
			"elitea.audit.actor.type": e.Actor.Type,
			"elitea.audit.actor.id":   e.Actor.ID,
		}
		if e.Tenant.ProjectID != nil {
			attrs["elitea.audit.tenant.project_id"] = strconv.FormatInt(*e.Tenant.ProjectID, 10)
		}
		if e.DeliverySeq != nil {
			attrs["elitea.audit.delivery_seq"] = strconv.FormatInt(*e.DeliverySeq, 10)
		}
		if e.OCSF != nil {
			attrs["elitea.audit.ocsf.class_uid"] = strconv.Itoa(e.OCSF.ClassUID)
		}
		if e.Chain != nil && e.Chain.Status != "" {
			// A receiver filters on it: the event is outside a verified chain
			// (E4.8a).
			attrs["elitea.audit.chain.status"] = e.Chain.Status
		}
		if e.Signal != nil {
			attrs["elitea.signal.type"] = e.Signal.Type
			attrs["elitea.signal.severity"] = e.Signal.Severity
			attrs["elitea.signal.category"] = e.Signal.Category
			if e.Chain != nil {
				attrs["elitea.signal.partition"] = e.Chain.Partition
			}
		}
		entries = append(entries, observability.LogEntry{
			EventName: EventName, Time: at, Severity: severity, Body: string(body), Attributes: attrs,
		})
	}
	if err := s.exporter.Export(ctx, entries); err != nil {
		var status *observability.LogsStatusError
		if errors.As(err, &status) {
			// The text of the exporter's error names the URL and the body
			// of the answer; the status is enough for the operator.
			return &ReceiverStatusError{Status: status.StatusCode}
		}
		return err
	}
	return nil
}

// signalSeverities maps a signal severity to its OTLP severity (ADR-0058
// E0.8a): info INFO, low WARN, medium ERROR, high ERROR3, critical FATAL.
var signalSeverities = map[string]otellog.Severity{
	"info":     otellog.SeverityInfo,
	"low":      otellog.SeverityWarn,
	"medium":   otellog.SeverityError,
	"high":     otellog.SeverityError3,
	"critical": otellog.SeverityFatal,
}

// otlpSeverity is a signal's own severity, else Info, or Warn on a deny or
// failure outcome. A signal severity outside the closed set reads as Error,
// never below what an unknown value might mean.
func otlpSeverity(e Event) otellog.Severity {
	if e.Signal != nil {
		if s, ok := signalSeverities[e.Signal.Severity]; ok {
			return s
		}
		return otellog.SeverityError
	}
	if e.Outcome == OutcomeDeny || e.Outcome == OutcomeFailure {
		return otellog.SeverityWarn
	}
	return otellog.SeverityInfo
}
