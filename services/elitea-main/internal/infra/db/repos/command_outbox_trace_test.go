package repos

import (
	"context"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestOutboxTraceContextExtractsW3CTraceparent(t *testing.T) {
	if tp, ts := outboxTraceContext(context.Background()); tp != "" || ts != "" {
		t.Fatalf("empty context yielded (%q, %q), want empty", tp, ts)
	}

	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	want := "00-" + traceID.String() + "-" + spanID.String() + "-01"

	validTS, err := trace.ParseTraceState("k1=" + strings.Repeat("a", 253))
	if err != nil || validTS.Len() == 0 {
		t.Fatalf("ParseTraceState(256B): %v", err)
	}
	ctx256 := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
		TraceState: validTS,
	}))
	tp, ts := outboxTraceContext(ctx256)
	if tp != want || len(ts) != 256 {
		t.Fatalf("256B outboxTraceContext = (%q, len=%d), want (%q, 256)", tp, len(ts), want)
	}

	for _, length := range []int{257, 1024} {
		raw := buildTraceState(length)
		if len(raw) != length {
			t.Fatalf("buildTraceState(%d) len = %d", length, len(raw))
		}
		oversized, parseErr := trace.ParseTraceState(raw)
		if parseErr != nil {
			t.Fatalf("ParseTraceState(%d): %v", length, parseErr)
		}
		ctxOver := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    traceID,
			SpanID:     spanID,
			TraceFlags: trace.FlagsSampled,
			TraceState: oversized,
		}))
		tpOver, tsOver := outboxTraceContext(ctxOver)
		if tpOver != want || tsOver != "" {
			t.Fatalf("oversized %d outboxTraceContext = (%q, %q), want (%q, empty)", length, tpOver, tsOver, want)
		}
	}
}

func buildTraceState(totalLen int) string {
	var parts []string
	rem := totalLen
	for i := 1; rem > 0; i++ {
		if len(parts) > 0 {
			rem-- // comma separator
		}
		prefix := "k" + string(rune('0'+i)) + "="
		chunk := min(rem, 250)
		parts = append(parts, prefix+strings.Repeat("b", chunk-len(prefix)))
		rem -= chunk
	}
	return strings.Join(parts, ",")
}

func TestValidOutboxHeaderValueRejectsControlsAndOversize(t *testing.T) {
	if validOutboxHeaderValue("", 256) {
		t.Fatal("empty string accepted")
	}
	if validOutboxHeaderValue("k=v\r\nx=1", 256) {
		t.Fatal("CRLF string accepted")
	}
	if validOutboxHeaderValue("k=v\x00", 256) {
		t.Fatal("NUL string accepted")
	}
	if validOutboxHeaderValue(strings.Repeat("x", 257), 256) {
		t.Fatal("257B string accepted under 256B limit")
	}
	if !validOutboxHeaderValue(strings.Repeat("x", 256), 256) {
		t.Fatal("256B printable ASCII rejected")
	}
}
