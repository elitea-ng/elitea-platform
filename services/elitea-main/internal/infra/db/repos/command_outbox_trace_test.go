package repos

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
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

// outboxInsertCapture is the sqlExecutor of insertCommandOutbox's unit
// tests: it keeps the arguments of the one statement.
type outboxInsertCapture struct{ args []any }

func (c *outboxInsertCapture) Exec(_ context.Context, _ string, arguments ...any) (pgconn.CommandTag, error) {
	if c.args == nil {
		c.args = arguments
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (*outboxInsertCapture) QueryRow(context.Context, string, ...any) sqlRow { return nil }

func (*outboxInsertCapture) Query(context.Context, string, ...any) (sqlRows, error) { return nil, nil }

// insertCommandOutbox writes the admitting span's traceparent, and the
// empty string when the admission has no valid span context: the admission
// still succeeds (ADR-0058 E8.2).
func TestInsertCommandOutboxWritesTheAdmittingTraceOrNothing(t *testing.T) {
	const traceparentArg, tracestateArg = 9, 10
	insert := func(ctx context.Context) (string, string) {
		t.Helper()
		capture := &outboxInsertCapture{}
		record := executiondomain.Admission{Outbox: executiondomain.OutboxRecord{ID: "outbox-1", ExecutionID: "execution-1"}}
		policy := ExecutionDispatchPolicy{CredentialProfile: profile.LegacyAdmission(false)}
		if err := insertCommandOutbox(ctx, capture, policy, record, admissionTiming{}); err != nil {
			t.Fatalf("insert: %v", err)
		}
		return capture.args[traceparentArg].(string), capture.args[tracestateArg].(string)
	}

	if tp, ts := insert(context.Background()); tp != "" || ts != "" {
		t.Fatalf("no span context wrote (%q, %q), want empty", tp, ts)
	}
	invalid := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{TraceFlags: trace.FlagsSampled}))
	if tp, ts := insert(invalid); tp != "" || ts != "" {
		t.Fatalf("an invalid span context wrote (%q, %q), want empty", tp, ts)
	}

	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	traced := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))
	if tp, ts := insert(traced); tp != "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01" || ts != "" {
		t.Fatalf("a traced admission wrote (%q, %q)", tp, ts)
	}
}
