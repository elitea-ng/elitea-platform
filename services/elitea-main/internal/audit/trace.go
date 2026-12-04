package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"go.opentelemetry.io/otel/trace"
)

// TraceIdentity answers the trace id and span id of an audit row recorded
// under ctx (ADR-0058 E10.1, issue 2473). It is the single place an audit row
// gets its trace identity: the HTTP audit middleware uses it for the
// request's own row, the recorder (fillTraceIdentity) builds on it for every
// other row, and trace id propagation into the logs (E8.12) is meant to align
// here.
//
// When ctx carries a valid OpenTelemetry span, the ids are that span's,
// hex-encoded exactly as legacy encoded them (`format(trace_id, '032x')`), so
// an audit row and its trace line up.
//
// Otherwise the ids are made up: 16 random bytes for the trace and 8 for the
// span, the W3C sizes. That is the case in every deployment without an OTLP
// endpoint (the no-op provider's span context is invalid), and for every row
// with no request at all: a kill switch self-test, a device token revocation,
// a scheduled run. One recorded event with no distributed tracer IS one trace
// of one span, and recording it as such is the truthful reading. Without it
// the Audit Trail's Traces view, which groups by trace, would not show the
// row.
//
// An entropy failure answers "", "": the row is still written (the database
// trigger of shared migration 0301 then fills the ids), it never fails.
func TraceIdentity(ctx context.Context) (traceID, spanID string) {
	if ctx != nil {
		if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
			return spanContext.TraceID().String(), spanContext.SpanID().String()
		}
	}
	return randomTraceIdentity()
}

// randomTraceIdentity makes up a trace id (16 bytes) and a span id (8 bytes),
// or answers "", "" on an entropy failure.
func randomTraceIdentity() (traceID, spanID string) {
	var identity [24]byte
	if _, err := rand.Read(identity[:]); err != nil {
		return "", ""
	}
	return hex.EncodeToString(identity[:16]), hex.EncodeToString(identity[16:])
}

// fillTraceIdentity gives event a trace identity when it has none. A writer
// that set a trace id keeps it (and its span id); a span id alone is not an
// identity, so it is replaced together with the trace id.
//
// Under a valid OpenTelemetry span the row joins that span's trace as a CHILD:
// the span's trace id, a span id of its own, and the span as its parent. The
// request's own row (the audit middleware's, which sets the span's ids
// through TraceIdentity) is then the trace's one parentless root, and a
// handler's event in the same request is not a second root with the same span
// id.
func fillTraceIdentity(ctx context.Context, event *Event) {
	if event.TraceID != "" {
		return
	}
	if ctx != nil {
		if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
			var span [8]byte
			if _, err := rand.Read(span[:]); err == nil {
				event.TraceID = spanContext.TraceID().String()
				event.SpanID = hex.EncodeToString(span[:])
				if event.ParentSpanID == "" {
					event.ParentSpanID = spanContext.SpanID().String()
				}
				return
			}
		}
	}
	event.TraceID, event.SpanID = randomTraceIdentity()
}
