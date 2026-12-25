package guidswitch_test

// The budget counters follow the projects to their GUIDs: each has the same value
// before and after, a stopped run goes on without counting twice, and the
// comparison with the ledger refuses a start while spend is not written yet.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const period = int64(1767225600)

// fakeCounters is the counter stream in memory.
type fakeCounters struct {
	mu     sync.Mutex
	totals map[string]int64
	adds   int
	// failAfter makes Add fail once that many adds were made (0: never).
	failAfter int
}

func newFakeCounters(totals map[string]int64) *fakeCounters {
	return &fakeCounters{totals: totals}
}

func (f *fakeCounters) List(context.Context) ([]guidswitch.BudgetCounter, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []guidswitch.BudgetCounter
	for subject, total := range f.totals {
		out = append(out, guidswitch.BudgetCounter{Subject: subject, Total: total})
	}
	return out, nil
}

func (f *fakeCounters) Total(_ context.Context, subject string) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	total, ok := f.totals[subject]
	return total, ok, nil
}

func (f *fakeCounters) Add(_ context.Context, subject, _ string, delta int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAfter > 0 && f.adds >= f.failAfter {
		return errors.New("the connection to NATS broke")
	}
	f.adds++
	f.totals[subject] += delta
	return nil
}

func subjectOf(scope, id string) string {
	return fmt.Sprintf("gateway.budget.counter.%s.%s.%d", scope, id, period)
}

// ledgerRows puts the spend of the counters into the ledger, in USD.
func ledgerRows(t *testing.T, pool *pgxpool.Pool) {
	exec(t, pool, `
INSERT INTO gateway.llm_budget_accumulators (project_id, scope, scope_id, period_start, period_end, accumulated_cost)
VALUES (1, 'project', '1', to_timestamp($1), to_timestamp($1 + 2678400), 1.5),
       (1, 'user',    '1:1', to_timestamp($1), to_timestamp($1 + 2678400), 0.25),
       (2, 'project', '2', to_timestamp($1), to_timestamp($1 + 2678400), 3)`, period)
}

func counterOptions(pool *pgxpool.Pool, counters guidswitch.BudgetCounters) guidswitch.Options {
	o := runtimeOptions(pool, nil)
	o.After = append(o.After, guidswitch.CountersStep{Counters: counters})
	return o
}

func oldCounters() map[string]int64 {
	return map[string]int64{
		subjectOf("project", "1"):  1_500_000_000,
		subjectOf("user", "1:1"):   250_000_000,
		subjectOf("project", "2"):  3_000_000_000,
		subjectOf("project", "99"): 42, // a project that does not exist
	}
}

func TestBudgetCountersHaveTheSameValueAfterTheSwitch(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	ledgerRows(t, pool)
	guid1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	guid2 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 2`)
	old := oldCounters()
	counters := newFakeCounters(old)

	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, counterOptions(pool, counters)))

	require.Equal(t, int64(1_500_000_000), counters.totals[subjectOf("project", guid1)])
	user1 := scalar[string](t, pool, `SELECT uuid::text FROM public.auth_core__user WHERE id = 1`)
	require.Equal(t, int64(250_000_000), counters.totals[subjectOf("user", guid1+":"+user1)], "the user part of the scope holds the GUID of the user")
	require.Equal(t, int64(3_000_000_000), counters.totals[subjectOf("project", guid2)])
	require.Equal(t, 3, counters.adds, "one add for each counter of an existing project")
	require.Len(t, counters.totals, 4+3, "the old subjects stay as the way back; the counter of a deleted project is not copied")

	// The ledger names the same subjects now.
	require.Equal(t, guid1+":"+user1, scalar[string](t, pool, `SELECT scope_id FROM gateway.llm_budget_accumulators WHERE scope = 'user'`))
	require.Equal(t, 2, scalar[int](t, pool, `SELECT count(*) FROM gateway.llm_budget_accumulators WHERE scope = 'project' AND scope_id IN ($1, $2)`, guid1, guid2))
	detail := scalar[string](t, pool, `SELECT detail::text FROM elitea_switch.progress WHERE step = 'budget-counters'`)
	require.Contains(t, detail, `"copied": 3`)
	require.Contains(t, detail, `"agree with the ledger": 3`)

	// A second run changes nothing and counts nothing twice.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, counterOptions(pool, counters)))
	require.Equal(t, 3, counters.adds)
}

// A run that is stopped in the middle of the copy goes on with the same command
// and counts nothing twice.
func TestBudgetCountersContinueAfterAStop(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	ledgerRows(t, pool)
	guid1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	old := oldCounters()
	counters := newFakeCounters(old)
	counters.failAfter = 2

	err := guidswitch.Run(ctx, pool, platformmigrations.IDColumns, counterOptions(pool, counters))
	require.ErrorContains(t, err, "the connection to NATS broke")
	require.Equal(t, 2, counters.adds)

	counters.failAfter = 0
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, counterOptions(pool, counters)))
	require.Equal(t, 3, counters.adds, "the counters that were copied before the stop are not added again")
	require.Equal(t, int64(1_500_000_000), counters.totals[subjectOf("project", guid1)])
}

func TestABudgetCounterWithAnotherNewValueStopsTheCopy(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ledgerRows(t, pool)
	guid1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	counters := newFakeCounters(map[string]int64{
		subjectOf("project", "1"):   1_500_000_000,
		subjectOf("project", guid1): 7, // someone wrote to the new subject
	})
	err := guidswitch.Run(context.Background(), pool, platformmigrations.IDColumns, counterOptions(pool, counters))
	require.ErrorIs(t, err, guidswitch.ErrCounterDiverged)
	require.Equal(t, 0, counters.adds)
}

func TestTheSwitchDoesNotStartWhileSpendIsNotInTheLedger(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	ledgerRows(t, pool)
	counters := newFakeCounters(map[string]int64{
		subjectOf("project", "1"): 1_500_000_000 + 2*guidswitch.DefaultBudgetTolerance, // two deltas are not written yet
		subjectOf("project", "2"): 3_000_000_000 + 100,                                 // rounding
	})
	require.ErrorIs(t, guidswitch.CheckCounters(ctx, pool, counters, 0), guidswitch.ErrCountersAhead)

	o := counterOptions(pool, counters)
	o.Preflight = func(ctx context.Context, p *pgxpool.Pool) error { return guidswitch.CheckCounters(ctx, p, counters, 0) }
	require.ErrorIs(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o), guidswitch.ErrCountersAhead)
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`), "nothing was started")

	require.NoError(t, guidswitch.CheckCounters(ctx, pool, counters, 3*guidswitch.DefaultBudgetTolerance), "a known difference can be accepted")
	require.NoError(t, guidswitch.CheckCounters(ctx, pool, nil, 0), "no counter stream is no check")
}
