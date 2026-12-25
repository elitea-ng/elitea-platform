package securitysignal

// The step content status the reference level reads at export time
// (ADR-0058 E7.1a, issue 2429), against run_steps of the ledgered corpus:
// one query per run for a batch of signals, and the status of each side.

import (
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// countingQuerier counts the queries a status read runs.
type countingQuerier struct {
	pool    *pgxpool.Pool
	queries int
}

func (c *countingQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries++
	return c.pool.Query(ctx, sql, args...)
}

// seedStep stores one step of run in project with an inputs side that is
// stored, and an outputs side that is empty, unless expired.
func seedStep(t *testing.T, pool *pgxpool.Pool, project int64, run string, seq int, expired bool) uuid.UUID {
	t.Helper()
	step := uuid.New()
	var expiredAt any
	var policy any
	if expired {
		expiredAt, policy = "2026-12-01T00:00:00Z", "step_content:30d"
	}
	// The run's head names its project: the status read joins it, for rows of
	// both forms.
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id) VALUES ($1, $2) ON CONFLICT (run_id) DO NOTHING`,
		run, testProjectOf(project)); err != nil {
		t.Fatalf("seed a run: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_guid, kind, actor, started_at, ended_at,
                                      inputs_digest, inputs_size, inputs_original_size, inputs_media_type, inputs_object_key,
                                      content_expired_at, content_expired_policy, prev_hash, hash)
VALUES ($1, $2, $3, 1, $4, 'tool_call', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', clock_timestamp(), clock_timestamp(),
        decode(repeat('ab', 32), 'hex'), 4, 4, 'application/json', $5,
        $6::timestamptz, $7, decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`,
		run, seq, step, testProjectOf(project), "k/"+step.String(), expiredAt, policy); err != nil {
		t.Fatalf("seed a step: %v", err)
	}
	return step
}

func TestReferenceStatusIsOneQueryPerRun(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	stored := seedStep(t, pool, 3, "run-a", 1, false)
	expired := seedStep(t, pool, 3, "run-a", 2, true)
	other := seedStep(t, pool, 3, "run-b", 1, false)
	foreign := seedStep(t, pool, 4, "run-c", 1, false)

	var keys []StepKey
	// Ten signals over two runs of project 3.
	for range 4 {
		keys = append(keys,
			StepKey{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: stored, Side: SideInputs},
			StepKey{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-b", StepID: other, Side: SideInputs})
	}
	keys = append(keys,
		StepKey{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: expired, Side: SideInputs},
		StepKey{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: stored, Side: SideOutputs})
	q := &countingQuerier{pool: pool}
	got, err := PostgresStepStatus{DB: q}.StepContentStatuses(ctx, keys)
	if err != nil {
		t.Fatal(err)
	}
	if q.queries != 2 {
		t.Fatalf("%d queries for 10 signals over 2 runs, want 2", q.queries)
	}
	for key, want := range map[StepKey]StepContentStatus{
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: stored, Side: SideInputs}:  StepContentStored,
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: stored, Side: SideOutputs}: StepContentEmpty,
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: expired, Side: SideInputs}: StepContentExpired,
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-b", StepID: other, Side: SideInputs}:   StepContentStored,
	} {
		if got[key] != want {
			t.Errorf("%+v = %s, want %s", key, got[key], want)
		}
	}

	// A step of another project's run, a step of another run of the same
	// project and an unknown step are absent: the status never crosses a
	// project or a run.
	q = &countingQuerier{pool: pool}
	got, err = PostgresStepStatus{DB: q}.StepContentStatuses(ctx, []StepKey{
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-c", StepID: foreign, Side: SideInputs},
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: other, Side: SideInputs},
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), RunID: "run-a", StepID: uuid.New(), Side: SideInputs},
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, status := range got {
		if status != StepContentAbsent {
			t.Errorf("%+v = %s, want absent", key, status)
		}
	}
	if q.queries != 2 {
		t.Fatalf("%d queries over two runs, want 2", q.queries)
	}
}

// The status read is an indexed read of one run, never a scan of the
// table.
func TestReferenceStatusUsesTheStepKey(t *testing.T) {
	pool := newLedgerPool(t, 2)
	ctx := context.Background()
	step := seedStep(t, pool, 3, "run-a", 1, false)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN `+stepStatusSQL, "run-a", testProjectOf(3), []uuid.UUID{step})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	// Either unique key of run_steps leads with run_id (run_steps_step_key,
	// run_steps_seq_key): both read one run through its index.
	joined := strings.Join(plan, "\n")
	if strings.Contains(joined, "Seq Scan") || !strings.Contains(joined, "Index") || !strings.Contains(joined, "run_id = ") {
		t.Fatalf("the status read is not an indexed read of one run:\n%s", joined)
	}
}
