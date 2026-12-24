package failmode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/pgtest"
)

// recovery_postgres_integration_test.go runs the issue #515 wedge against a
// REAL PostgreSQL, with the SHIPPED DDL.
//
// The unit tests model the two writers. This one does not model anything: it
// executes the production statements — outageDedupSQL, outageUpsertSQL,
// selectOutageRowsSQL, finalizeRowSQL and countOutageRowsSQL — against the
// tables services/elitea-main/migrations/shared creates. Three of those
// statements were written for this fix and had never been parsed by Postgres;
// a model cannot report a syntax error, a wrong column name or a type the
// column will not take.
//
// It runs only when ELITEA_TEST_DATABASE_URL names a database:
//
//	podman run -d --name pg -e POSTGRES_PASSWORD=postgres -p 55515:5432 postgres:16-trixie
//	ELITEA_TEST_DATABASE_URL='postgres://postgres:postgres@127.0.0.1:55515/postgres?sslmode=disable' \
//	  GOWORK=off go test -run TestPostgres ./internal/failmode/

const databaseURLEnv = "ELITEA_TEST_DATABASE_URL"

// migrationFiles are the shipped files that create every table this test
// touches. They are READ from the repository rather than copied here, so a
// column this code needs and the migration does not create fails the test.
var migrationFiles = []string{
	"0067_gateway_budget_schema.sql",
	"0084_budget_usage_dimensions.sql",
	"0101_gateway_usage_event_execution_id.sql",
}

// writeBackUpsertSQL is the write-back consumer's guarded UPSERT. The consumer
// lives in another Go module (services/elitea-scheduler,
// internal/budgetwriteback/store.go upsertSQL) which this module cannot import,
// so the statement is repeated here — as it already is in
// services/elitea-main/migrations/corpus_postgres_integration_test.go. What it
// proves is the half of the invariant this package cannot reach on its own:
// while the row is outage-owned the consumer's UPSERT matches NO row, and after
// the recovery pass releases it the same statement applies.
const writeBackUpsertSQL = `INSERT INTO gateway.llm_budget_accumulators AS acc
		(project_id, org_id, scope, scope_id, period_start, period_end,
		 accumulated_cost, outage_mode, reconciled, last_updated)
	VALUES ($1, $2, $3, $4, to_timestamp($5), to_timestamp($6),
		$7::numeric / 1000000000, false, false, now())
	ON CONFLICT (scope, scope_id, period_start) DO UPDATE SET
		accumulated_cost = acc.accumulated_cost + EXCLUDED.accumulated_cost,
		last_updated = now()
	WHERE NOT (acc.outage_mode AND NOT acc.reconciled)`

// openTestPool creates a private database (pgtest, issue 3528), applies the
// shipped gateway DDL to it and returns a pool. It skips the test when no
// server is configured. A shared database let internal/requestlog's DDL and
// these writes deadlock each other across packages (SQLSTATE 40P01).
func openTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv(databaseURLEnv) == "" {
		skipPostgresTest(t, "set %s to run the outage-recovery integration test", databaseURLEnv)
	}
	// Read the migrations BEFORE creating anything, so a missing file skips
	// instead of leaving a database behind.
	ddl := make([][]byte, 0, len(migrationFiles))
	for _, name := range migrationFiles {
		path := filepath.Join("..", "..", "..", "elitea-main", "migrations", "shared", name)
		sql, err := os.ReadFile(path)
		if err != nil {
			skipPostgresTest(t, "cannot read the shipped migration %s: %v", name, err)
		}
		ddl = append(ddl, sql)
	}
	pool := pgtest.Database(t, "gw_failmode", 8)
	for i, sql := range ddl {
		if _, err := pool.Exec(t.Context(), string(sql)); err != nil {
			t.Fatalf("apply %s: %v", migrationFiles[i], err)
		}
	}
	return pool
}

// pgFixture is one isolated project/scope for a single test.
type pgFixture struct {
	pool      *pgxpool.Pool
	store     *Store
	db        DB
	projectID objectids.ProjectID
	scopeID   string
	period    int64
	periodEnd int64
}

func newPGFixture(t *testing.T) *pgFixture {
	t.Helper()
	pool := openTestPool(t)
	ctx := t.Context()

	// A project id and a period unique to this test, so parallel runs and
	// left-over rows from an earlier run cannot interfere.
	projectID := 900_000 + int(time.Now().UnixNano()%90_000)
	scopeID := fmt.Sprint(projectID)
	period := time.Now().Unix() - int64(projectID)

	if _, err := pool.Exec(ctx,
		`INSERT INTO gateway.project_budget (project_id, hard_limit_usd, is_unlimited, soft_alert_pct)
		 VALUES ($1, 100, false, 80)`, projectID); err != nil {
		t.Fatalf("seed project_budget: %v", err)
	}
	// No row cleanup: the private database is dropped when the test ends.

	db := NewPoolDB(pool)
	return &pgFixture{
		pool: pool, store: NewStore(db), db: db,
		projectID: objectids.ProjectIDFromTestNumber(uint64(projectID)), scopeID: scopeID,
		period: period, periodEnd: period + 86_400,
	}
}

// outageDelta builds a billed outage-window delta for this fixture.
func (f *pgFixture) outageDelta(eventID string, nano int64) OutageDelta {
	return OutageDelta{
		ProjectID:    f.projectID,
		Scope:        ScopeProject,
		ScopeID:      f.scopeID,
		EventID:      eventID,
		PeriodStart:  f.period,
		PeriodEnd:    f.periodEnd,
		DeltaNanoUSD: nano,
	}
}

// state reads the accumulated nano-USD and the outage flags straight out of the
// table.
func (f *pgFixture) state(t *testing.T) (nano int64, outage, reconciled bool) {
	t.Helper()
	err := f.pool.QueryRow(t.Context(),
		`SELECT (accumulated_cost * $3)::bigint, outage_mode, reconciled
		   FROM gateway.llm_budget_accumulators
		  WHERE scope = $1 AND scope_id = $2`,
		ScopeProject, f.scopeID, NanoUSD).Scan(&nano, &outage, &reconciled)
	if err != nil {
		t.Fatalf("read accumulator: %v", err)
	}
	return nano, outage, reconciled
}

// writeBack runs the consumer's guarded UPSERT and reports whether it applied.
func (f *pgFixture) writeBack(t *testing.T, nano int64) bool {
	t.Helper()
	tag, err := f.pool.Exec(t.Context(), writeBackUpsertSQL,
		f.projectID, nil, ScopeProject, f.scopeID, f.period, f.periodEnd, nano)
	if err != nil {
		t.Fatalf("write-back upsert: %v", err)
	}
	return tag.RowsAffected() == 1
}

// reconciler builds a Reconciler over the real pool and the given counter.
func (f *pgFixture) reconciler(c Counter) *Reconciler {
	r := NewReconciler(f.db, c, NewDegradedCounters(), nil)
	r.sweepInterval = 0 // driven by SweepOnce, never by a ticker, in this test
	return r
}

// TestPostgres_OutageRowWedgesTheWriteBackAndTheSweepClearsIt is the whole
// defect and the whole fix, against real SQL.
func TestPostgres_OutageRowWedgesTheWriteBackAndTheSweepClearsIt(t *testing.T) {
	f := newPGFixture(t)
	ctx := t.Context()

	// One failed counter operation: the gateway writes the outage-window row.
	if err := f.store.PersistOutageDelta(ctx, f.outageDelta(newUUID(t), 3*NanoUSD)); err != nil {
		t.Fatalf("persist outage delta: %v", err)
	}
	nano, outage, reconciled := f.state(t)
	if nano != 3*NanoUSD || !outage || reconciled {
		t.Fatalf("after the outage write: nano=%d outage=%v reconciled=%v", nano, outage, reconciled)
	}

	// The write-back consumer is now barred from the row. This is the wedge:
	// every later delta for this scope matches no row and is deferred.
	if f.writeBack(t, 4*NanoUSD) {
		t.Fatal("the write-back UPSERT applied to an outage-owned row; the guard is not holding")
	}
	if f.writeBack(t, 5*NanoUSD) {
		t.Fatal("the second write-back UPSERT applied to an outage-owned row")
	}
	if nano, _, _ := f.state(t); nano != 3*NanoUSD {
		t.Fatalf("durable spend = %d, want it frozen at %d while the row is wedged", nano, 3*NanoUSD)
	}

	// The gauge read reports the held row.
	if got := countOutageRows(t, f.pool); got < 1 {
		t.Fatalf("countOutageRowsSQL returned %d, want at least the one held row", got)
	}

	// The sweep, with no breaker edge anywhere.
	counter := newFakeCounter()
	counter.totals[counter.BudgetSubject(ScopeProject, f.scopeID, f.period)] = 3 * NanoUSD
	f.reconciler(counter).SweepOnce(ctx)

	_, outage, reconciled = f.state(t)
	if outage || !reconciled {
		t.Fatalf("after the sweep: outage=%v reconciled=%v, want false/true", outage, reconciled)
	}

	// The consumer owns the row again and its deferred deltas apply.
	if !f.writeBack(t, 4*NanoUSD) || !f.writeBack(t, 5*NanoUSD) {
		t.Fatal("the write-back UPSERT still matches no row after recovery")
	}
	if nano, _, _ := f.state(t); nano != 12*NanoUSD {
		t.Fatalf("durable spend = %d, want all three amounts (%d)", nano, 12*NanoUSD)
	}
}

// TestPostgres_SweepKeepsTheRowWhileNATSIsDown is the negative control against
// real SQL: a scope that is genuinely in outage keeps its row, and the
// write-back consumer stays barred from it.
func TestPostgres_SweepKeepsTheRowWhileNATSIsDown(t *testing.T) {
	f := newPGFixture(t)
	ctx := t.Context()

	if err := f.store.PersistOutageDelta(ctx, f.outageDelta(newUUID(t), 2*NanoUSD)); err != nil {
		t.Fatalf("persist outage delta: %v", err)
	}

	counter := newFakeCounter()
	r := f.reconciler(counter)
	down := false
	r.SetHealthCheck(func() bool { return down })
	for range 5 {
		r.SweepOnce(ctx)
	}
	if _, outage, _ := f.state(t); !outage {
		t.Fatal("the sweep released a row while NATS was unreachable")
	}
	if f.writeBack(t, NanoUSD) {
		t.Fatal("the write-back UPSERT applied while the row was still held")
	}

	// NATS returns; the same sweep releases the row.
	down = true
	r.SweepOnce(ctx)
	if _, outage, _ := f.state(t); outage {
		t.Fatal("the sweep did not release the row after NATS returned")
	}
}

// TestPostgres_OutageWriteIsExactlyOnceAgainstTheConsumer proves the dedup gate
// on real SQL, in both orders. The delta of a request that entered the outage
// window on a single failed increment IS published, so the consumer sees it;
// only gateway.processed_event_ids stops the money being counted twice.
func TestPostgres_OutageWriteIsExactlyOnceAgainstTheConsumer(t *testing.T) {
	f := newPGFixture(t)
	ctx := t.Context()

	// Order A — the gateway first. A consumer that later claims the same id
	// finds it taken and contributes nothing.
	eventA := newUUID(t)
	if err := f.store.PersistOutageDelta(ctx, f.outageDelta(eventA, 3*NanoUSD)); err != nil {
		t.Fatalf("persist outage delta: %v", err)
	}
	if claimed := claimEvent(t, f.pool, eventA); claimed {
		t.Fatal("the consumer claimed an event id the outage write had already taken")
	}

	// Order B — the consumer first. The outage write must add nothing and must
	// NOT flag a row whose money is already durable.
	eventB := newUUID(t)
	if claimed := claimEvent(t, f.pool, eventB); !claimed {
		t.Fatal("a fresh event id was not claimable")
	}
	before, _, _ := f.state(t)
	if err := f.store.PersistOutageDelta(ctx, f.outageDelta(eventB, 9*NanoUSD)); err != nil {
		t.Fatalf("persist outage delta: %v", err)
	}
	after, _, _ := f.state(t)
	if after != before {
		t.Fatalf("durable spend moved from %d to %d on an already-applied event", before, after)
	}
}

// TestPostgres_SnapshotStillReadsTheDurableTier keeps the shipped tiered_hybrid
// mode working: acc_found and age_seconds must still come off the accumulator
// row, both while it is outage-owned and after the sweep releases it. They are
// the durable tier of enforcement, and a fix that broke them would trade a
// frozen figure for no figure at all.
func TestPostgres_SnapshotStillReadsTheDurableTier(t *testing.T) {
	f := newPGFixture(t)
	ctx := t.Context()

	// Before any spend: no accumulator row, so a fresh zero snapshot.
	snap, err := f.store.ReadSnapshot(ctx, f.projectID, ScopeProject, f.scopeID, f.period)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if snap.Found || snap.AccumulatedNano != 0 || snap.HardLimitNano != 100*NanoUSD {
		t.Fatalf("empty-period snapshot = %+v", snap)
	}

	if err := f.store.PersistOutageDelta(ctx, f.outageDelta(newUUID(t), 90*NanoUSD)); err != nil {
		t.Fatalf("persist outage delta: %v", err)
	}

	// While the row is outage-owned the durable tier still reports it, and the
	// FSM still blocks a request that is over the ceiling.
	snap, err = f.store.ReadSnapshot(ctx, f.projectID, ScopeProject, f.scopeID, f.period)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if !snap.Found {
		t.Fatal("acc_found is false while an outage row exists; the durable tier cannot see the spend")
	}
	if snap.AccumulatedNano != 90*NanoUSD {
		t.Fatalf("AccumulatedNano = %d, want %d", snap.AccumulatedNano, 90*NanoUSD)
	}
	if snap.Age > time.Minute {
		t.Fatalf("age_seconds = %v; a fresh write must not read as a stale snapshot", snap.Age)
	}
	params := Params{Mode: ModeTieredHybrid, PGFreshness: 5 * time.Minute, ExpectedReplicas: 1}
	if dec := Decide(false, 0, 0, snap, 20*NanoUSD, params); dec.Verdict != Block402 {
		t.Fatalf("degraded verdict = %v (state %v), want Block402 from the durable tier", dec.Verdict, dec.State)
	}

	// After the sweep, the same read answers from the same row.
	counter := newFakeCounter()
	counter.totals[counter.BudgetSubject(ScopeProject, f.scopeID, f.period)] = 90 * NanoUSD
	f.reconciler(counter).SweepOnce(ctx)

	snap, err = f.store.ReadSnapshot(ctx, f.projectID, ScopeProject, f.scopeID, f.period)
	if err != nil {
		t.Fatalf("read snapshot after recovery: %v", err)
	}
	if !snap.Found || snap.AccumulatedNano != 90*NanoUSD {
		t.Fatalf("post-recovery snapshot = %+v, want the same durable figure", snap)
	}
	if dec := Decide(false, 0, 0, snap, 20*NanoUSD, params); dec.Verdict != Block402 {
		t.Fatalf("post-recovery degraded verdict = %v, want Block402", dec.Verdict)
	}
}

// ─── helpers ─────────────────────────────────────────────────────────────────

// countOutageRows runs the production gauge query.
func countOutageRows(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), countOutageRowsSQL).Scan(&n); err != nil {
		t.Fatalf("countOutageRowsSQL: %v", err)
	}
	return n
}

// claimEvent runs the write-back consumer's dedup claim and reports whether the
// id was newly inserted.
func claimEvent(t *testing.T, pool *pgxpool.Pool, eventID string) bool {
	t.Helper()
	var got string
	err := pool.QueryRow(t.Context(),
		`INSERT INTO gateway.processed_event_ids (event_id) VALUES ($1)
		 ON CONFLICT DO NOTHING RETURNING event_id`, eventID).Scan(&got)
	if err != nil {
		return false
	}
	return got != ""
}

// newUUID returns a fresh event id. gateway.processed_event_ids.event_id and
// gateway.llm_usage_events.event_id are both UUID columns, so the id the
// gateway generates (uuid.NewString) is the shape that has to be written here.
func newUUID(t *testing.T) string {
	t.Helper()
	return uuid.NewString()
}

// healthyDelta is a billed delta with reporting dimensions, so the
// usage-ledger half of the write runs too. The model name is longer than its
// VARCHAR(128) column: it must be trimmed, never fail the money write.
func (f *pgFixture) healthyDelta(eventID string, nano int64) OutageDelta {
	d := f.outageDelta(eventID, nano)
	user := 5
	d.Usage = &UsageDimensions{
		UserID: &user, Provider: "openai", Model: strings.Repeat("m", 300),
		PromptTokens: 3, CompletionTokens: 4, OccurredAtUnix: f.period + 60,
		ExecutionID: strings.Repeat("e", 300),
	}
	return d
}

// ledgerRows counts the usage-ledger rows of one event.
func (f *pgFixture) ledgerRows(t *testing.T, eventID string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM gateway.llm_usage_events WHERE event_id = $1`, eventID).Scan(&n); err != nil {
		t.Fatalf("count ledger rows: %v", err)
	}
	return n
}

// consumerApply models the write-back consumer's Apply for one delta against
// the real tables: claim the event id, then the guarded UPSERT. It reports
// whether the money was added.
func (f *pgFixture) consumerApply(t *testing.T, eventID string, nano int64) bool {
	t.Helper()
	if !claimEvent(t, f.pool, eventID) {
		return false
	}
	return f.writeBack(t, nano)
}

// TestPostgres_HealthyWrite covers PersistHealthyDelta ([human decision]
// 2026-10-16, "Healthy write", option A) against the shipped DDL.
func TestPostgres_HealthyWrite(t *testing.T) {
	t.Run("a fresh row stays healthy and gets one ledger row", func(t *testing.T) {
		f := newPGFixture(t)
		evt := newUUID(t)
		if err := f.store.PersistHealthyDelta(t.Context(), f.healthyDelta(evt, 3*NanoUSD)); err != nil {
			t.Fatalf("persist healthy delta: %v", err)
		}
		nano, outage, _ := f.state(t)
		if nano != 3*NanoUSD || outage {
			t.Fatalf("nano=%d outage=%v, want %d and a healthy row", nano, outage, 3*NanoUSD)
		}
		if n := f.ledgerRows(t, evt); n != 1 {
			t.Fatalf("ledger rows = %d, want 1", n)
		}
	})

	t.Run("a healthy row gets the delta added and stays healthy", func(t *testing.T) {
		f := newPGFixture(t)
		if !f.writeBack(t, 2*NanoUSD) {
			t.Fatal("seed write-back did not apply")
		}
		if err := f.store.PersistHealthyDelta(t.Context(), f.healthyDelta(newUUID(t), 3*NanoUSD)); err != nil {
			t.Fatalf("persist healthy delta: %v", err)
		}
		nano, outage, _ := f.state(t)
		if nano != 5*NanoUSD || outage {
			t.Fatalf("nano=%d outage=%v, want %d and a healthy row", nano, outage, 5*NanoUSD)
		}
		// The consumer is not barred from the row afterwards.
		if !f.writeBack(t, NanoUSD) {
			t.Fatal("the healthy write left the row barred to the consumer")
		}
	})

	t.Run("an outage-owned row takes the outage fallback and stays outage-owned", func(t *testing.T) {
		f := newPGFixture(t)
		if err := f.store.PersistOutageDelta(t.Context(), f.outageDelta(newUUID(t), 4*NanoUSD)); err != nil {
			t.Fatalf("seed outage delta: %v", err)
		}
		evt := newUUID(t)
		if err := f.store.PersistHealthyDelta(t.Context(), f.healthyDelta(evt, 3*NanoUSD)); err != nil {
			t.Fatalf("persist healthy delta: %v", err)
		}
		nano, outage, reconciled := f.state(t)
		if nano != 7*NanoUSD || !outage || reconciled {
			t.Fatalf("nano=%d outage=%v reconciled=%v, want %d and still outage-owned", nano, outage, reconciled, 7*NanoUSD)
		}
		if n := f.ledgerRows(t, evt); n != 1 {
			t.Fatalf("ledger rows = %d, want 1", n)
		}
	})

	t.Run("an event the consumer already applied adds nothing", func(t *testing.T) {
		f := newPGFixture(t)
		evt := newUUID(t)
		if !f.consumerApply(t, evt, 3*NanoUSD) {
			t.Fatal("the consumer could not apply a fresh event")
		}
		if err := f.store.PersistHealthyDelta(t.Context(), f.healthyDelta(evt, 3*NanoUSD)); err != nil {
			t.Fatalf("persist healthy delta: %v", err)
		}
		if nano, _, _ := f.state(t); nano != 3*NanoUSD {
			t.Fatalf("nano=%d, want %d: an already-applied event was billed again", nano, 3*NanoUSD)
		}
		if n := f.ledgerRows(t, evt); n != 0 {
			t.Fatalf("ledger rows = %d, want 0 (the consumer's delta carried no usage)", n)
		}
	})

	t.Run("a consumer redelivery after the healthy write lands once", func(t *testing.T) {
		f := newPGFixture(t)
		evt := newUUID(t)
		if err := f.store.PersistHealthyDelta(t.Context(), f.healthyDelta(evt, 3*NanoUSD)); err != nil {
			t.Fatalf("persist healthy delta: %v", err)
		}
		if f.consumerApply(t, evt, 3*NanoUSD) {
			t.Fatal("the consumer applied an event the healthy write had already claimed")
		}
		if nano, _, _ := f.state(t); nano != 3*NanoUSD {
			t.Fatalf("nano=%d, want %d: the money landed twice", nano, 3*NanoUSD)
		}
		if n := f.ledgerRows(t, evt); n != 1 {
			t.Fatalf("ledger rows = %d, want 1", n)
		}
	})
}

// TestPostgres_LedgerRowCarriesReasoningTokens runs the reasoning insert of
// shared migration 0225 (ADR-0038 decision 5) against the real table: with the
// column present, a row with a count writes it, on both paths.
func TestPostgres_LedgerRowCarriesReasoningTokens(t *testing.T) {
	f := newPGFixture(t)
	if _, err := f.pool.Exec(t.Context(),
		`ALTER TABLE gateway.llm_usage_events ADD COLUMN IF NOT EXISTS reasoning_tokens BIGINT NOT NULL DEFAULT 0`); err != nil {
		t.Fatalf("add the 0225 column: %v", err)
	}
	for name, persist := range map[string]func(*Store, context.Context, OutageDelta) error{
		"outage":  (*Store).PersistOutageDelta,
		"healthy": (*Store).PersistHealthyDelta,
	} {
		evt := newUUID(t)
		d := f.healthyDelta(evt, 1_000)
		d.Usage.ReasoningTokens = 412
		if err := persist(NewStore(f.db), t.Context(), d); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var reasoning int64
		if err := f.pool.QueryRow(t.Context(),
			`SELECT reasoning_tokens FROM gateway.llm_usage_events WHERE event_id = $1`, evt).Scan(&reasoning); err != nil {
			t.Fatalf("%s: read the ledger row: %v", name, err)
		}
		if reasoning != 412 {
			t.Fatalf("%s: reasoning_tokens = %d, want 412", name, reasoning)
		}
	}
}
