package repos

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestOutboxTraceContextExtractsW3CTraceparent(t *testing.T) {
	if tp, ts := outboxTraceContext(context.Background()); tp != "" || ts != "" {
		t.Fatalf("empty context yielded (%q, %q), want empty", tp, ts)
	}

	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	}))

	tp, _ := outboxTraceContext(ctx)
	want := "00-" + traceID.String() + "-" + spanID.String() + "-01"
	if tp != want {
		t.Fatalf("outboxTraceContext traceparent = %q, want %q", tp, want)
	}
}
