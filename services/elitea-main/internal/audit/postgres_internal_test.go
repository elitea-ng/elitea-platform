package audit

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// A value longer than its column makes PostgreSQL refuse the whole INSERT with
// 22001 — and, batched, every row batched with it. Truncation here is what
// keeps one over-long action from losing 64 unrelated audit rows.
func TestNormalizeClampsEveryColumnToItsDeclaredWidth(t *testing.T) {
	event := normalize(t.Context(), Event{
		EventType:    strings.Repeat("e", 100),
		Action:       strings.Repeat("a", 900),
		HTTPMethod:   strings.Repeat("M", 30),
		HTTPRoute:    strings.Repeat("/", 900),
		ActorLabel:   "system:" + strings.Repeat("u", 400), // an allowed prefix: clamped, not dropped
		EntityType:   strings.Repeat("t", 100),
		EntityName:   strings.Repeat("n", 400),
		TraceID:      strings.Repeat("f", 64),
		SpanID:       strings.Repeat("f", 32),
		ParentSpanID: strings.Repeat("f", 32),
	})

	for _, check := range []struct {
		column string
		value  string
		limit  int
	}{
		{"event_type", event.EventType, maxEventType},
		{"action", event.Action, maxAction},
		{"http_method", event.HTTPMethod, maxHTTPMethod},
		{"http_route", event.HTTPRoute, maxHTTPRoute},
		{"actor_label", event.ActorLabel, maxActorLabel},
		{"entity_type", event.EntityType, maxEntityType},
		{"entity_name", event.EntityName, maxEntityName},
		{"trace_id", event.TraceID, maxTraceID},
		{"span_id", event.SpanID, maxSpanID},
		{"parent_span_id", event.ParentSpanID, maxParentSpanID},
	} {
		if len(check.value) != check.limit {
			t.Errorf("%s clamped to %d bytes, want %d", check.column, len(check.value), check.limit)
		}
	}
}

// Cutting a multi-byte character in half produces invalid UTF-8, which
// PostgreSQL rejects outright — turning an over-long value into exactly the
// lost row the clamp exists to prevent.
func TestClampCutsOnRuneBoundaries(t *testing.T) {
	// 20 three-byte runes = 60 bytes, clamped to a 32-byte column.
	clamped := clamp(strings.Repeat("日", 20), maxEventType)
	if len(clamped) > maxEventType {
		t.Fatalf("clamped to %d bytes, want <= %d", len(clamped), maxEventType)
	}
	if !isValidUTF8(clamped) {
		t.Fatalf("clamp produced invalid UTF-8: %q", clamped)
	}
	if clamped != strings.Repeat("日", 10) {
		t.Fatalf("clamped = %q, want 10 whole runes", clamped)
	}
}

func isValidUTF8(value string) bool {
	for _, r := range value {
		if r == '�' {
			return false
		}
	}
	return true
}

// The two NOT NULL columns with no database default must never reach the
// INSERT empty: a NULL there fails the row, and an empty event_type would also
// be filtered out by every tab the SPA offers.
func TestNormalizeFillsTheNotNullColumns(t *testing.T) {
	event := normalize(t.Context(), Event{})
	if event.EventType != "api" {
		t.Errorf("event_type = %q, want the api default", event.EventType)
	}
	if event.Action == "" {
		t.Error("action is empty; the column is NOT NULL")
	}
	if event.Timestamp.IsZero() {
		t.Error("timestamp is zero")
	}
	if time.Since(event.Timestamp) > time.Minute {
		t.Errorf("timestamp = %v, want roughly now", event.Timestamp)
	}
}

// A nil recorder is a working no-op: a composition without a database must
// record nothing rather than panic on its first administrative request. This is
// the typed-nil shape that took /healthz down once already.
func TestNilRecorderIsAWorkingNoOp(t *testing.T) {
	recorder := NewPostgresRecorder(nil, nil)
	if recorder != nil {
		t.Fatal("NewPostgresRecorder(nil) returned a live recorder")
	}
	recorder.Record(t.Context(), Event{Action: "x"})
	if err := recorder.Flush(t.Context()); err != nil {
		t.Fatalf("Flush on a nil recorder: %v", err)
	}
	if err := recorder.Close(t.Context()); err != nil {
		t.Fatalf("Close on a nil recorder: %v", err)
	}
	if dropped := recorder.Dropped(); dropped != 0 {
		t.Fatalf("Dropped = %d on a nil recorder", dropped)
	}
}

// An unaudited request must reach a handler that annotates unconditionally,
// unchanged — and cost nothing.
func TestAnnotateWithoutASlotIsHarmless(t *testing.T) {
	Annotate(t.Context(), Annotation{Action: "x", EntityID: ID(int64(1))})
}

func TestAnnotationOverwritesOnlyWhatItSets(t *testing.T) {
	ctx, slot := ContextWithAnnotationSlot(t.Context())
	Annotate(ctx, Annotation{Action: "user.suspend", EntityType: "user"})
	Annotate(ctx, Annotation{EntityID: ID(int64(42))})

	annotation, present := slot.Read()
	if !present {
		t.Fatal("the slot reports no annotation after two writes")
	}
	if annotation.Action != "user.suspend" {
		t.Errorf("action = %q; the second call cleared it", annotation.Action)
	}
	if annotation.EntityType != "user" {
		t.Errorf("entity_type = %q; the second call cleared it", annotation.EntityType)
	}
	if annotation.EntityID == nil || *annotation.EntityID != 42 {
		t.Errorf("entity_id = %v, want 42", annotation.EntityID)
	}
}

var (
	traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanIDPattern  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// ADR-0058 E10.1: an event with no trace id is written with one, so the
// Audit Trail's Traces view, which groups by trace, shows it. Two events get
// two different traces: each is its own one-span trace.
func TestNormalizeGivesAnUntracedEventATraceIdentity(t *testing.T) {
	first := normalize(t.Context(), Event{Action: "kill switch self-test"})
	second := normalize(t.Context(), Event{Action: "kill switch self-test"})
	if !traceIDPattern.MatchString(first.TraceID) || !spanIDPattern.MatchString(first.SpanID) {
		t.Fatalf("trace_id %q / span_id %q, want 32 and 16 lower-case hex digits", first.TraceID, first.SpanID)
	}
	if first.TraceID == second.TraceID || first.SpanID == second.SpanID {
		t.Fatalf("two untraced events share an identity: %q/%q", first.TraceID, first.SpanID)
	}
}

// With a valid OpenTelemetry span in the context, the row joins that span's
// trace as a child: the span's trace id, a span id of its own and the span as
// its parent. The audit middleware's row of the same request carries the
// span's own ids (TraceIdentity), so it stays the trace's one root.
func TestNormalizeTakesTheTraceIdentityFromTheOTelSpan(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))

	event := normalize(ctx, Event{Action: "x"})
	if event.TraceID != traceID.String() {
		t.Fatalf("trace_id = %q, want the span's %s", event.TraceID, traceID)
	}
	if !spanIDPattern.MatchString(event.SpanID) || event.SpanID == spanID.String() {
		t.Fatalf("span_id = %q, want a span id of its own", event.SpanID)
	}
	if event.ParentSpanID != spanID.String() {
		t.Fatalf("parent_span_id = %q, want the request span %s", event.ParentSpanID, spanID)
	}
	if rootTrace, rootSpan := TraceIdentity(ctx); rootTrace != traceID.String() || rootSpan != spanID.String() {
		t.Fatalf("TraceIdentity = %q/%q, want the span's own ids for the request's row", rootTrace, rootSpan)
	}

	// A writer that set its own trace id keeps it.
	kept := normalize(ctx, Event{TraceID: "abc", SpanID: "def"})
	if kept.TraceID != "abc" || kept.SpanID != "def" || kept.ParentSpanID != "" {
		t.Fatalf("a set identity was replaced: %+v", kept)
	}
}

// Record takes the identity on the caller's goroutine: the span lives in the
// caller's context, which the background writer never sees.
func TestRecordTakesTheTraceIdentityFromTheCallersContext(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("0af7651916cd43dd8448eb211c80319c")
	spanID, _ := trace.SpanIDFromHex("b7ad6b7169203331")
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID,
	}))
	recorder := &PostgresRecorder{queue: make(chan item, 1)}
	recorder.Record(context.WithoutCancel(ctx), Event{Action: "x"})
	queued := <-recorder.queue
	if queued.event.TraceID != traceID.String() || queued.event.ParentSpanID != spanID.String() {
		t.Fatalf("queued ids = %q/%q, want a child of the caller's span", queued.event.TraceID, queued.event.ParentSpanID)
	}
}

// credential_format (shared 0375) is written only for the one value the
// column holds. Every other row uses the statement that names no 0375
// column, so it writes as before on a table that has not run 0375.
func TestInsertNamesCredentialFormatOnlyForAWarnedLegacyToken(t *testing.T) {
	plain := normalize(t.Context(), Event{EventType: "api", Action: "a", CredentialFormat: "v2"})
	if plain.CredentialFormat != "" {
		t.Fatalf("an unknown credential_format %q survived normalize", plain.CredentialFormat)
	}
	statement, arguments := insertStatement(plain)
	if statement != insertSQL || strings.Contains(statement, "credential_format") || len(arguments) != 25 {
		t.Fatalf("a plain row names credential_format or has %d arguments", len(arguments))
	}

	warned := normalize(t.Context(), Event{EventType: "api", Action: "a", CredentialFormat: CredentialFormatLegacy})
	statement, arguments = insertStatement(warned)
	if statement != insertWithCredentialFormatSQL || len(arguments) != 26 || arguments[25] != CredentialFormatLegacy {
		t.Fatalf("a warned row = %d arguments, last %v", len(arguments), arguments[len(arguments)-1])
	}
	if strings.Count(statement, "$") != 26 {
		t.Fatalf("the warned statement has %d placeholders, want 26", strings.Count(statement, "$"))
	}
}

// shared 0399 (ADR-0064 F.3): a row an agent made is written with the
// statement that names the eight new columns; every other row keeps the
// statements that name none, so a replica that runs before the migration
// still writes every row it writes today. A value outside a closed
// vocabulary is not written, and every free-text field is clamped to its
// column.
func TestInsertNamesTheAgenticColumnsOnlyForAnAgentsStep(t *testing.T) {
	plain := normalize(t.Context(), Event{EventType: "api", Action: "a"})
	if statement, _ := insertStatement(plain); statement != insertSQL || strings.Contains(statement, "mcp_client") {
		t.Fatalf("a plain row names an agentic column: %s", statement)
	}

	agent := normalize(t.Context(), Event{
		EventType: "api", Action: "a", CredentialKind: CredentialKindMCP, Via: ViaMCP, MCPClient: "Example Client", Tool: "apply_plan",
		PlanID: "plan-1", ApprovalID: "approval-1", CriticalApply: CriticalApplyClient, ConversationID: "c-1", TurnID: "t-1",
	})
	statement, arguments := insertStatement(agent)
	if statement != insertAgenticSQL || len(arguments) != 34 || strings.Count(statement, "$") != 34 {
		t.Fatalf("an agent's step = %d arguments, %d placeholders", len(arguments), strings.Count(statement, "$"))
	}
	if agent.CredentialKind != CredentialKindMCP {
		t.Fatalf("credential kind %q, want mcp", agent.CredentialKind)
	}
	want := []any{"mcp", "Example Client", "apply_plan", "plan-1", "approval-1", "client", "c-1", "t-1"}
	for n, w := range want {
		if arguments[26+n] != w {
			t.Errorf("argument %d = %v, want %v", 27+n, arguments[26+n], w)
		}
	}
	if arguments[25] != nil {
		t.Errorf("credential_format = %v, want NULL for a row with none", arguments[25])
	}

	bad := normalize(t.Context(), Event{EventType: "api", Action: "a", Via: "robot", CriticalApply: "elsewhere",
		Tool: strings.Repeat("t", maxTool+50), PlanID: strings.Repeat("p", maxPlanID+1)})
	if bad.Via != "" || bad.CriticalApply != "" || len(bad.Tool) != maxTool || len(bad.PlanID) != maxPlanID {
		t.Fatalf("a value outside the vocabulary or width survived normalize: %+v", bad)
	}
	if statement, _ := insertStatement(bad); statement != insertAgenticSQL {
		t.Fatalf("a row with a tool still names the agentic columns")
	}
}

func TestMCPIsAKnownCredentialKindAndAnUnknownOneStillIsNot(t *testing.T) {
	if !KnownCredentialKind("mcp") || !KnownCredentialKind(CredentialKindMCP) {
		t.Fatal("mcp is not a known credential kind")
	}
	for _, kind := range []string{"", "MCP", "api", "password", "mcp "} {
		if KnownCredentialKind(kind) {
			t.Errorf("%q is a known credential kind", kind)
		}
	}
	if normalize(t.Context(), Event{CredentialKind: "api"}).CredentialKind != "" {
		t.Error("an unknown kind survived normalize")
	}
}
