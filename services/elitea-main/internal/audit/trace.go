package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"go.opentelemetry.io/otel/trace"
)

// TraceIdentity answers the trace id and span id of an audit row recorded
// under ctx (ADR-0058 E10.1, issue 2473). It is the single place an audit row
// gets its trace identity: the HTTP audit middleware and the recorder's
// normalize both call it, and trace id propagation into the logs (E8.12) is
// meant to align here.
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
// trigger of shared migration 0300 then fills the ids), it never fails.
func TraceIdentity(ctx context.Context) (traceID, spanID string) {
	if ctx != nil {
		if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
			return spanContext.TraceID().String(), spanContext.SpanID().String()
		}
	}
	var identity [24]byte
	if _, err := rand.Read(identity[:]); err != nil {
		return "", ""
	}
	return hex.EncodeToString(identity[:16]), hex.EncodeToString(identity[16:])
}

// fillTraceIdentity gives event a trace identity when it has none. A writer
// that set a trace id keeps it (and its span id); a span id alone is not an
// identity, so it is replaced together with the trace id.
func fillTraceIdentity(ctx context.Context, event *Event) {
	if event.TraceID != "" {
		return
	}
	event.TraceID, event.SpanID = TraceIdentity(ctx)
}
