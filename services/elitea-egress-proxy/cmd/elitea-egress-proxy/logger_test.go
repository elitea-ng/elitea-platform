package main

// ADR-0058 E8.12 (#2448): the process logger, built the way main builds it,
// writes the trace_id and span_id of a line inside a span beside its
// support_ref, and neither key on a line outside a span.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

func loggerLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &line); err != nil {
		t.Fatalf("line %q: %v", buf.String(), err)
	}
	return line
}

func TestTheProcessLoggerWritesTheTraceAndSpanIDOfALineInASpan(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(context.Background(),
		trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))
	ctx = faults.WithSupportRef(ctx, "sr-0123456789abcdef")

	var buf bytes.Buffer
	newLogger(&buf, slog.LevelInfo).InfoContext(ctx, "inside a span")
	line := loggerLine(t, &buf)
	if line["trace_id"] != traceID.String() || line["span_id"] != spanID.String() || line["support_ref"] != "sr-0123456789abcdef" {
		t.Fatalf("line = %v, want trace_id, span_id and support_ref", line)
	}

	buf.Reset()
	newLogger(&buf, slog.LevelInfo).InfoContext(context.Background(), "outside a span")
	line = loggerLine(t, &buf)
	if _, ok := line["trace_id"]; ok {
		t.Fatalf("trace_id on a line outside a span: %v", line)
	}
	if _, ok := line["span_id"]; ok {
		t.Fatalf("span_id on a line outside a span: %v", line)
	}
}
