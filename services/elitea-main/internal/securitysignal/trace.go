package securitysignal

import (
	"context"

	"go.opentelemetry.io/otel/trace"
)

// spanTraceID is the trace id of the valid OpenTelemetry span ctx carries,
// in lower-case hex, or "" when there is none (ADR-0058 section 11, E8.24).
// Ingest uses it for a signal whose producer named no trace id, so a signal
// raised inside a traced request carries that request's trace id in
// correlation.trace_id and in the trace_id column (shared 0323).
//
// It never makes an id up: no valid span means no trace id. That differs on
// purpose from audit.TraceIdentity, which invents one so that an audit row
// forms a trace of its own; a signal's trace id is only ever a join key to a
// real trace.
func spanTraceID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceID().String()
}
