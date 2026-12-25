package securitysignal

// The trace id column of the ledger (shared 0323, ADR-0058 E8.24, issue
// 2696) against a real PostgreSQL built from the ledgered migration corpus.
// Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise
// (newLedgerPool).

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
)

// tracedContext is the context of a request under a valid span of trace
// traceHex.
func tracedContext(t *testing.T, traceHex string) context.Context {
	t.Helper()
	traceID, err := trace.TraceIDFromHex(traceHex)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatal(err)
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	return trace.ContextWithSpanContext(context.Background(), sc)
}

func ingestUnder(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ing *Ingester, in Input) Row {
	t.Helper()
	var row Row
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, err = ing.Ingest(ctx, tx, in)
		return err
	}); err != nil {
		t.Fatalf("ingest %s: %v", in.Type, err)
	}
	return row
}

func storedTraceID(t *testing.T, pool *pgxpool.Pool, id int64) *string {
	t.Helper()
	var traceID *string
	if err := pool.QueryRow(context.Background(),
		`SELECT trace_id FROM elitea_runtime.security_signals WHERE id = $1`, id).Scan(&traceID); err != nil {
		t.Fatal(err)
	}
	return traceID
}

func TestLedgerTraceIDIsTheRequestTraceOrNull(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	const requestTrace = "4bf92f3577b34da6a3ce929d0e0e4736"

	t.Run("inside a traced request", func(t *testing.T) {
		row := ingestUnder(t, tracedContext(t, requestTrace), pool, ing, validInput())
		got := storedTraceID(t, pool, row.ID)
		if got == nil || *got != requestTrace {
			t.Fatalf("trace_id %v, want %s", got, requestTrace)
		}
		c := canonicalOf(t, row)
		if c.Correlation == nil || c.Correlation.TraceID != requestTrace {
			t.Fatalf("the chained form's correlation %+v does not carry the request trace", c.Correlation)
		}
	})
	t.Run("the producer's trace id wins over the span", func(t *testing.T) {
		in := validInput()
		in.TraceID = "0AF7651916CD43DD8448EB211C80319C"
		row := ingestUnder(t, tracedContext(t, requestTrace), pool, ing, in)
		got := storedTraceID(t, pool, row.ID)
		if got == nil || *got != "0af7651916cd43dd8448eb211c80319c" {
			t.Fatalf("trace_id %v, want the producer's id in lower case", got)
		}
	})
	t.Run("no span", func(t *testing.T) {
		row := ingestUnder(t, context.Background(), pool, ing, validInput())
		if got := storedTraceID(t, pool, row.ID); got != nil {
			t.Fatalf("trace_id %q without a span, want NULL", *got)
		}
		if c := canonicalOf(t, row); c.Correlation != nil && c.Correlation.TraceID != "" {
			t.Fatalf("a trace id was made up: %q", c.Correlation.TraceID)
		}
	})
	t.Run("an invalid span", func(t *testing.T) {
		ctx := trace.ContextWithSpanContext(context.Background(), trace.SpanContext{})
		row := ingestUnder(t, ctx, pool, ing, validInput())
		if got := storedTraceID(t, pool, row.ID); got != nil {
			t.Fatalf("trace_id %q under an invalid span, want NULL", *got)
		}
	})
}

func TestLedgerTraceIDChangeKeepsTheChainVerified(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	ctx := tracedContext(t, "4bf92f3577b34da6a3ce929d0e0e4736")
	var rows []Row
	for range 3 {
		rows = append(rows, ingestUnder(t, ctx, pool, ing, validInput()))
	}
	partition := rows[0].Partition
	if report := verifyEpoch(t, pool, partition, rows[0].Epoch); report.Break != nil {
		t.Fatalf("the chain does not verify before the change: %v", report.Break)
	}
	// An ordinary UPDATE, triggers on: the append-only trigger does not
	// cover the column, so it is admitted.
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_runtime.security_signals SET trace_id = $2 WHERE id = $1`,
		rows[1].ID, "0af7651916cd43dd8448eb211c80319c"); err != nil {
		t.Fatalf("update trace_id: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_runtime.security_signals SET trace_id = NULL WHERE id = $1`, rows[2].ID); err != nil {
		t.Fatalf("clear trace_id: %v", err)
	}
	report := verifyEpoch(t, pool, partition, rows[0].Epoch)
	if report.Break != nil {
		t.Fatalf("changing trace_id broke verification: %v", report.Break)
	}
	// A value that is not a trace id is refused by the column's CHECK.
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_runtime.security_signals SET trace_id = 'not-a-trace' WHERE id = $1`, rows[0].ID); err == nil {
		t.Fatal("a malformed trace id was stored")
	}
}

// A producer cannot put anything but a W3C trace id into the column: ingest
// drops a value outside 32 hex digits (grammar.go TraceID), even under a
// valid span, and Append never copies an invalid one. That is why the
// column is on the no-person-identity list of
// TestLedgerColumnsHoldNoPersonIdentity.
func TestLedgerTraceIDRefusesAnythingButATraceID(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	for _, smuggled := range []string{
		"alice@example.com",
		"user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000042",
		"4bf92f3577b34da6a3ce929d0e0e473",   // 31 digits
		"4bf92f3577b34da6a3ce929d0e0e473g",  // not hex
		"4bf92f3577b34da6a3ce929d0e0e47361", // 33 digits
		"00000000000000000000000000000000",
	} {
		for _, traced := range []bool{false, true} {
			ctx := context.Background()
			if traced {
				ctx = tracedContext(t, "4bf92f3577b34da6a3ce929d0e0e4736")
			}
			in := validInput()
			in.TraceID = smuggled
			row := ingestUnder(t, ctx, pool, ing, in)
			if got := storedTraceID(t, pool, row.ID); got != nil {
				t.Errorf("%q (traced %v) stored trace_id %q, want NULL", smuggled, traced, *got)
			}
			if c := canonicalOf(t, row); c.Correlation != nil && c.Correlation.TraceID != "" {
				t.Errorf("%q (traced %v) reached the chained form as %q", smuggled, traced, c.Correlation.TraceID)
			}
		}
	}
	// Append given an entry with an invalid id directly copies nothing.
	e := testEntry(7, 1)
	e.Correlation.TraceID = "alice@example.com"
	var row Row
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		row, err = NewAppender(nil).Append(context.Background(), tx, e)
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if got := storedTraceID(t, pool, row.ID); got != nil {
		t.Fatalf("Append copied an invalid trace id %q", *got)
	}
}
