package audit

// ADR-0058 E11.7 (issue 3370): a column type change on centry.audit_events
// while the recorder keeps its connection, the way shared 0336 widened
// entity_id under replicas of the previous release, against a real
// PostgreSQL in the convention of chain_postgres_integration_test.go (same
// TestMain and template). Runs when ELITEA_TEST_DATABASE_URL is set; skips
// otherwise.

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// The recorder holds one connection, so the batch after the change runs on
// the connection that prepared the insert (and ran the chain trigger) before
// it. Another session narrows entity_id back to integer before the recorder
// starts (the table as it was before 0336), and then applies 0336 itself: the
// widening under its table lock and its cached-plan refresh of the trigger
// and canonical-form functions. Every row is stored, the dropped counter and
// Dropped() do not move. Whether PostgreSQL raised 0A000 (the recorder then
// resent the batch once) or re-planned silently is logged: the first CI run
// (2026-12-08) logged no 0A000, so this test proves the outcome, no loss and
// no duplicate, and the resend itself is proven by postgres_retry_test.go.
// Every call is bounded by one deadline, so a regression fails instead of
// hanging the package.
func TestABatchPreparedBeforeAColumnTypeChangeIsStored(t *testing.T) {
	pool := newChainPool(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	other, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)

	if _, err := other.Exec(ctx, `ALTER TABLE centry.audit_events ALTER COLUMN entity_id TYPE integer`); err != nil {
		t.Fatalf("narrow entity_id to its type before 0336: %v", err)
	}

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	recorder := newPostgresRecorder(pool, slog.New(slog.DiscardHandler), newRowsDropped(meter))
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Minute)
		defer closeCancel()
		_ = recorder.Close(closeCtx)
	})

	entity := func(id int64) *int64 { return &id }
	recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: "POST /before", EntityType: "user", EntityID: entity(1)})
	if err := recorder.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// The change, from another session, while the recorder's connection
	// keeps the prepared insert: 0336 widens entity_id to bigint and
	// refreshes the cached plans of the functions that read the table.
	applyMigrationFile(t, other, "shared/0336_audit_events_chain_form_v3.sql")
	var entityType string
	if err := other.QueryRow(ctx, `
SELECT data_type FROM information_schema.columns
 WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = 'entity_id'`).Scan(&entityType); err != nil {
		t.Fatal(err)
	}
	if entityType != "bigint" {
		t.Fatalf("entity_id is %s after 0336, want bigint: the change under test did not happen", entityType)
	}

	const after = 5
	for i := range after {
		recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: fmt.Sprintf("POST /after-%d", i), EntityType: "user", EntityID: entity(int64(i + 2))})
	}
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}

	var before, stored int64
	if err := other.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE action = 'POST /before'),
       count(*) FILTER (WHERE action LIKE 'POST /after-%')
  FROM centry.audit_events`).Scan(&before, &stored); err != nil {
		t.Fatal(err)
	}
	if before != 1 || stored != after {
		t.Fatalf("stored %d row(s) before and %d after the change; want 1 and %d (no loss, no duplicate)", before, stored, after)
	}
	if got := recorder.Dropped(); got != 0 {
		t.Fatalf("Dropped() = %d, want 0", got)
	}
	if got := droppedRows(t, reader); len(got) != 0 {
		t.Fatalf("dropped counter %v, want no samples", got)
	}
	// The record issue 3370 asks for: whether the plain INSERT meets 0A000
	// at all once 0336's function refresh has run.
	t.Logf("SQLSTATE 0A000 after the column type change: %v (batches resent: %d)",
		recorder.retries.Load() > 0, recorder.retries.Load())
}
