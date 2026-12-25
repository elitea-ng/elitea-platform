package auditexport

import (
	"context"
	"testing"

	otellog "go.opentelemetry.io/otel/log"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Each signal severity maps to its OTLP severity, and a signal record
// carries the signal attributes (ADR-0058 E0.8a).
func TestOTLPSeverityFollowsTheSignalSeverity(t *testing.T) {
	want := map[securitysignal.Severity]otellog.Severity{
		securitysignal.SeverityInfo:     otellog.SeverityInfo,
		securitysignal.SeverityLow:      otellog.SeverityWarn,
		securitysignal.SeverityMedium:   otellog.SeverityError,
		securitysignal.SeverityHigh:     otellog.SeverityError3,
		securitysignal.SeverityCritical: otellog.SeverityFatal,
	}
	for severity, otlp := range want {
		row := goldenRow(t, func(c *securitysignal.Canonical) { c.Signal.Severity = severity })
		event, err := FromSignalRow(row)
		if err != nil {
			t.Fatal(err)
		}
		logs := &fakeLogs{}
		sink, _ := NewOTLPSink(logs)
		if err := sink.Send(context.Background(), []Event{event}); err != nil {
			t.Fatal(err)
		}
		got := logs.entries[0]
		if got.Severity != otlp {
			t.Errorf("severity %s: OTLP %v, want %v", severity, got.Severity, otlp)
		}
		for key, value := range map[string]string{
			"elitea.signal.type": "content.prompt_injection", "elitea.signal.severity": string(severity),
			"elitea.signal.category": "content", "elitea.signal.partition": objectids.ProjectIDFromTestNumber(3).String(),
		} {
			if got.Attributes[key] != value {
				t.Errorf("severity %s: attribute %s = %q, want %q", severity, key, got.Attributes[key], value)
			}
		}
	}
}

// Other sources keep Info, or Warn on a deny or failure outcome, and carry
// no signal attribute.
func TestOTLPSeverityOfOtherSources(t *testing.T) {
	logs := &fakeLogs{}
	sink, _ := NewOTLPSink(logs)
	ok := testEvents(1, 1)[0]
	failed := ok
	failed.Outcome = OutcomeFailure
	if err := sink.Send(context.Background(), []Event{ok, failed}); err != nil {
		t.Fatal(err)
	}
	if logs.entries[0].Severity != otellog.SeverityInfo || logs.entries[1].Severity != otellog.SeverityWarn {
		t.Fatalf("severities %v %v", logs.entries[0].Severity, logs.entries[1].Severity)
	}
	if _, ok := logs.entries[0].Attributes["elitea.signal.type"]; ok {
		t.Fatal("an admin audit record carries a signal attribute")
	}
}
