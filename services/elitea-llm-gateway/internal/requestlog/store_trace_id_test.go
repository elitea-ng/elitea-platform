package requestlog

// ADR-0058 E8.12 (#2448): the request-log row carries the request's trace
// id, a column group of its own with its own latch (shared 0365).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/trace"
)

// missingColumnsExecer refuses a statement that names any of columns, the
// way Postgres does: a 42703 naming the first missing column it meets.
type missingColumnsExecer struct {
	columns    []string
	statements []string
}

func (e *missingColumnsExecer) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	e.statements = append(e.statements, sql)
	for _, column := range e.columns {
		if strings.Contains(sql, column) {
			return pgconn.CommandTag{}, &pgconn.PgError{
				Code:    "42703",
				Message: `column "` + column + `" of relation "llm_request_logs" does not exist`,
			}
		}
	}
	return pgconn.CommandTag{}, nil
}

const sampleTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"

func withSpanContext(t *testing.T, request *http.Request) *http.Request {
	t.Helper()
	traceID, err := trace.TraceIDFromHex(sampleTraceID)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatal(err)
	}
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	return request.WithContext(trace.ContextWithSpanContext(request.Context(), spanContext))
}

func TestTheMiddlewareRecordsTheTraceIDOfTheRequestSpan(t *testing.T) {
	var reported string
	record := serveThrough(t, func(w http.ResponseWriter, _ *http.Request) {
		if reporter, ok := w.(TraceIDReporter); ok {
			reported = reporter.TraceID()
		}
		w.WriteHeader(http.StatusOK)
	}, withSpanContext(t, httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)))
	if record.TraceID != sampleTraceID {
		t.Fatalf("record.TraceID = %q, want %q", record.TraceID, sampleTraceID)
	}
	if reported != sampleTraceID {
		t.Fatalf("the writer reported %q, want %q", reported, sampleTraceID)
	}
}

func TestARequestWithNoSpanRecordsNoTraceID(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
	// A client header is not a span context: it is never read here.
	request.Header.Set("traceparent", "00-"+strings.Repeat("ab", 16)+"-"+strings.Repeat("cd", 8)+"-01")
	record := serveThrough(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}, request)
	if record.TraceID != "" {
		t.Fatalf("record.TraceID = %q, want none", record.TraceID)
	}
}

// The trace id is bound after the event id, and a row without one binds NULL.
func TestWriteBatch_BindsTheTraceID(t *testing.T) {
	db := &capturingExecer{}
	records := []Record{{EventID: uuid.New(), TraceID: sampleTraceID}, {EventID: uuid.New()}, {EventID: uuid.New(), TraceID: "not-a-trace-id"}}
	if err := NewStore(db).WriteBatch(context.Background(), records); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(db.sql, "event_id, trace_id)") {
		t.Fatalf("statement does not name trace_id after event_id: %s", db.sql)
	}
	perRow := columnsPerRow + 2
	if len(db.args) != 3*perRow {
		t.Fatalf("bound %d args, want %d", len(db.args), 3*perRow)
	}
	if db.args[perRow-1] != sampleTraceID || db.args[2*perRow-1] != nil || db.args[3*perRow-1] != nil {
		t.Fatalf("trace ids bound as %v, %v and %v", db.args[perRow-1], db.args[2*perRow-1], db.args[3*perRow-1])
	}
}

// A batch with no trace id never names the column, so the skew of 0365
// costs untraced traffic nothing.
func TestWriteBatch_ABatchWithNoTraceIDDoesNotNameTheColumn(t *testing.T) {
	db := &capturingExecer{}
	if err := NewStore(db).WriteBatch(context.Background(), []Record{{EventID: uuid.New()}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(db.sql, "trace_id") {
		t.Fatalf("an untraced batch named trace_id: %s", db.sql)
	}
}

// A database without the column (a gateway that rolled out before 0365)
// keeps every row and loses only the trace id, for one latch interval.
func TestWriteBatch_FallsBackWhenTheTraceIDColumnIsAbsent(t *testing.T) {
	db := &missingColumnExecer{column: "trace_id"}
	store := NewStore(db)
	clock := time.Unix(1_700_000_000, 0)
	store.now = func() time.Time { return clock }
	records := []Record{{EventID: uuid.New(), TraceID: sampleTraceID, ReasoningToks: 3}, {EventID: uuid.New()}}

	if err := store.WriteBatch(context.Background(), records); err != nil {
		t.Fatalf("a missing trace_id must not lose the batch: %v", err)
	}
	if len(db.statements) != 2 {
		t.Fatalf("statements = %d, want the refused one and one retry", len(db.statements))
	}
	retry := db.statements[1]
	if strings.Contains(retry, "trace_id") || !strings.Contains(retry, "event_id") || !strings.Contains(retry, "reasoning_tokens") {
		t.Fatalf("the retry must drop only trace_id: %s", retry)
	}
	if len(db.args[1]) != 2*(columnsPerRow+1) {
		t.Fatalf("retry bound %d args, want %d", len(db.args[1]), 2*(columnsPerRow+1))
	}
	if !store.latched(&store.traceIDUntil) || store.latched(&store.eventIDUntil) {
		t.Fatalf("latches: trace_id %v event_id %v; want only trace_id", store.latched(&store.traceIDUntil), store.latched(&store.eventIDUntil))
	}
	// Latched: the next batch does not name the column again.
	if err := store.WriteBatch(context.Background(), records); err != nil {
		t.Fatal(err)
	}
	if len(db.statements) != 3 || strings.Contains(db.statements[2], "trace_id") {
		t.Fatalf("the latch did not hold: %v", db.statements[2:])
	}
	// The latch expires and the id is written again.
	clock = clock.Add(legacyColumnsRetry + time.Second)
	db.column = "no-such-column"
	if err := store.WriteBatch(context.Background(), records); err != nil {
		t.Fatal(err)
	}
	if last := db.statements[len(db.statements)-1]; !strings.Contains(last, "trace_id") {
		t.Fatalf("the trace id did not come back after the latch: %s", last)
	}
}

// Before 0302 and 0365 both: the event id and the trace id are each latched
// by the refusal that names it, and the rows are written without both.
func TestWriteBatch_LatchesTheEventIDAndTraceIDSeparately(t *testing.T) {
	db := &missingColumnsExecer{columns: []string{"event_id", "trace_id"}}
	store := NewStore(db)
	records := []Record{{EventID: uuid.New(), TraceID: sampleTraceID}}
	if err := store.WriteBatch(context.Background(), records); err != nil {
		t.Fatalf("missing columns must not lose the batch: %v", err)
	}
	last := db.statements[len(db.statements)-1]
	if strings.Contains(last, "trace_id") || strings.Contains(last, "event_id") {
		t.Fatalf("the last statement still names a missing column: %s", last)
	}
	if !store.latched(&store.traceIDUntil) || !store.latched(&store.eventIDUntil) {
		t.Fatalf("latches: trace_id %v event_id %v; want both", store.latched(&store.traceIDUntil), store.latched(&store.eventIDUntil))
	}
}

func TestValidTraceID(t *testing.T) {
	for id, want := range map[string]bool{
		sampleTraceID:                      true,
		"":                                 false,
		"00000000000000000000000000000000": false,
		"4BF92F3577B34DA6A3CE929D0E0E4736": false,
		"4bf92f3577b34da6a3ce929d0e0e473":  false,
		"4bf92f3577b34da6a3ce929d0e0e473g": false,
	} {
		if got := validTraceID(id); got != want {
			t.Errorf("validTraceID(%q) = %v, want %v", id, got, want)
		}
	}
}
