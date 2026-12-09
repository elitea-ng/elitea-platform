package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

func oneLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
		t.Fatalf("line %q: %v", buf.String(), err)
	}
	return entry
}

func TestErrKeepsItsStringAndGainsCodeCauseAndSupportRef(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, Options{})
	ctx := faults.WithSupportRef(context.Background(), "sr-0123456789abcdef")
	fault := faults.New(faults.ToolkitSettingsUnresolved, fmt.Errorf("resolve: %w", errors.New("toolkit settings resolution is unavailable")), slog.Int("toolkit_id", 104))
	faults.Log(ctx, logger, slog.LevelError, fault)
	line := oneLine(t, &buf)
	if line["msg"] != faults.ToolkitSettingsUnresolved.Sentence() || line["code"] != "toolkit.settings_unresolved" {
		t.Fatalf("line = %v", line)
	}
	if line["err"] != fault.Error() {
		t.Fatalf("err = %v, want today's string %q", line["err"], fault.Error())
	}
	if line["support_ref"] != "sr-0123456789abcdef" || line["toolkit_id"] != float64(104) || line["action"] == "" {
		t.Fatalf("line = %v", line)
	}
	cause, _ := line["cause"].([]any)
	if len(cause) != 3 {
		t.Fatalf("cause = %v", line["cause"])
	}
}

func TestAPlainErrorLineIsUnchangedExceptForItsChain(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, Options{})
	logger.Error("index registry maintenance failed", "err", errors.New("flat"))
	line := oneLine(t, &buf)
	if line["err"] != "flat" || line["code"] != nil || line["cause"] != nil || line["support_ref"] != nil {
		t.Fatalf("a flat error line changed: %v", line)
	}
}

func TestLevelFromEnvKeepsEachServicesVariable(t *testing.T) {
	env := map[string]string{"GATEWAY_LOG_LEVEL": "debug"}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	if got := LevelFromEnv(lookup, "GATEWAY_LOG_LEVEL", "ELITEA_LOG_LEVEL"); got != slog.LevelDebug {
		t.Fatalf("gateway level = %v", got)
	}
	if got := LevelFromEnv(lookup, "ELITEA_LOG_LEVEL"); got != slog.LevelInfo {
		t.Fatalf("unset level = %v, want Info (unchanged)", got)
	}
	env["ELITEA_LOG_LEVEL"] = "WARN"
	if got := LevelFromEnv(lookup, "ELITEA_LOG_LEVEL"); got != slog.LevelWarn {
		t.Fatalf("level = %v", got)
	}
	if !strings.Contains(slog.LevelInfo.String(), "INFO") {
		t.Fatal("unreachable")
	}
}

// tracedContext is a context holding a valid span context, as a server
// span's context holds one (ADR-0058 E8.12).
func tracedContext(t *testing.T) (context.Context, trace.SpanContext) {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatal(err)
	}
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	return trace.ContextWithSpanContext(context.Background(), spanContext), spanContext
}

func TestALineInsideASpanCarriesItsTraceAndSpanID(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, Options{})
	ctx, spanContext := tracedContext(t)
	ctx = faults.WithSupportRef(ctx, "sr-0123456789abcdef")
	logger.InfoContext(ctx, "model request admitted")
	line := oneLine(t, &buf)
	if line["trace_id"] != spanContext.TraceID().String() || line["span_id"] != spanContext.SpanID().String() {
		t.Fatalf("line = %v, want trace_id %s and span_id %s", line, spanContext.TraceID(), spanContext.SpanID())
	}
	if line["support_ref"] != "sr-0123456789abcdef" {
		t.Fatalf("support_ref = %v, want it beside the trace id", line["support_ref"])
	}
	if got := line["trace_id"].(string); len(got) != 32 || strings.ToLower(got) != got {
		t.Fatalf("trace_id %q is not 32 lower-case hex digits", got)
	}
	if got := line["span_id"].(string); len(got) != 16 {
		t.Fatalf("span_id %q is not 16 hex digits", got)
	}
}

func TestALineOutsideASpanHasNeitherTraceKey(t *testing.T) {
	cases := map[string]context.Context{
		"no span":          context.Background(),
		"invalid span":     trace.ContextWithSpanContext(context.Background(), trace.SpanContext{}),
		"support ref only": faults.WithSupportRef(context.Background(), "sr-0123456789abcdef"),
	}
	for name, ctx := range cases {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			New(&buf, Options{}).InfoContext(ctx, "no span here")
			line := oneLine(t, &buf)
			if _, ok := line["trace_id"]; ok {
				t.Fatalf("trace_id present outside a span: %v", line)
			}
			if _, ok := line["span_id"]; ok {
				t.Fatalf("span_id present outside a span: %v", line)
			}
		})
	}
}

func TestWrapAddsTheTraceIDsToo(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(Wrap(slog.NewJSONHandler(&buf, nil), nil))
	ctx, spanContext := tracedContext(t)
	logger.WarnContext(ctx, "wrapped")
	line := oneLine(t, &buf)
	if line["trace_id"] != spanContext.TraceID().String() || line["span_id"] != spanContext.SpanID().String() {
		t.Fatalf("line = %v", line)
	}
}

func TestACallerTraceIDIsNotDuplicated(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, Options{})
	ctx, _ := tracedContext(t)
	logger.InfoContext(ctx, "own", "trace_id", "caller")
	if count := strings.Count(buf.String(), `"trace_id"`); count != 1 {
		t.Fatalf("trace_id written %d times: %s", count, buf.String())
	}
}

func TestALineWithNoSpanDoesNotAllocateForTheTraceIDs(t *testing.T) {
	ctx := context.Background()
	var record slog.Record
	allocs := testing.AllocsPerRun(100, func() { addTraceIDs(ctx, &record) })
	if allocs != 0 {
		t.Fatalf("addTraceIDs allocated %v times with no span", allocs)
	}
}
