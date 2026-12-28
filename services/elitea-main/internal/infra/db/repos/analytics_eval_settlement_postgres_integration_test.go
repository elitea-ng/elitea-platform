package repos

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

func plantLedgerRow(t *testing.T, pool *pgxpool.Pool, executionID, model, operation string, at time.Time, prompt, completion int64, cost string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
INSERT INTO gateway.llm_usage_events
    (event_id, project_id, user_id, provider, model, prompt_tokens, completion_tokens, cost_usd,
     period_start, period_end, occurred_at, execution_id, operation)
VALUES (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', 'openai', $1, $2, $3, $4::numeric, $5, $5::timestamptz + interval '1 day', $5, $6, $7)`,
		model, prompt, completion, cost, at, executionID, operation)
	require.NoError(t, err, "plant ledger row")
}

func plantRunStep(t *testing.T, pool *pgxpool.Pool, executionID string, seq int, kind, summary string, at time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_steps
    (run_id, seq, step_id, generation, project_id, kind, actor, started_at, ended_at, summary, prev_hash, hash)
VALUES ($1, $2, gen_random_uuid(), 1, 1, $3, 'user:00000000-0000-0000-0000-000000000007', $4, $4, $5::jsonb,
        decode(repeat('00', 32), 'hex'), decode(repeat('01', 32), 'hex'))`, executionID, seq, kind, at, summary)
	require.NoError(t, err, "plant run step")
	// The read counts the steps of the runs whose head names the project.
	_, err = pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id)
VALUES ($1, '00000000-0000-0000-0000-000000000001') ON CONFLICT (run_id) DO NOTHING`, executionID)
	require.NoError(t, err, "plant run step head")
}

// The settled cost comes from the ledger, a late row settles the run on the
// next read, and the cases and the agents add up to the run (issues 4142 and
// 4163).
func TestEvaluationRunSettlesFromTheLedger(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewAnalyticsRepo(pool)
	runs := &EvalRunsRepo{pool: pool}
	ctx := context.Background()
	at := time.Now().UTC().Add(-3 * time.Minute)

	// The estimate is deliberately not the billed price.
	plantModelPrice(t, pool, "openai", "gpt-4o", "1.00000000", "1.00000000")
	seedEvalRun(t, pool, 1, 4001, at.Add(-time.Minute))
	_, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.eval_runs SET finished_at = $1 WHERE id = '00000000-0000-0000-0000-000000000001'`, at.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, runs.RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21), "exec-a", ""))

	plantRunCall(t, pool, 1, 7, "exec-a", at, "gpt-4o", 200, 100, 50)
	plantRunCall(t, pool, 1, 7, "exec-a", at, "gpt-4o", 200, 40, 4)
	plantRunCall(t, pool, 1, 7, evalCall(1, "judge", 21), at, "gpt-4o", 200, 30, 5)
	plantRunStep(t, pool, "exec-a", 1, "model_call", `{"agent_depth":0,"input_tokens":100,"output_tokens":50}`, at)
	plantRunStep(t, pool, "exec-a", 2, "model_call", `{"agent_depth":1,"agent_name":"Researcher","input_tokens":40,"output_tokens":4}`, at)
	plantRunStep(t, pool, "exec-a", 3, "tool_call", `{"agent_depth":1,"agent_name":"Researcher"}`, at)
	plantLedgerRow(t, pool, "exec-a", "gpt-4o", "llm", at, 100, 50, "0.00300000")
	plantLedgerRow(t, pool, evalCall(1, "judge", 21), "gpt-4o", "llm", at, 30, 5, "0.00000070")
	// Neither a tool operation nor another run's row is part of it.
	plantLedgerRow(t, pool, "exec-a", "web_search", "tool", at, 0, 0, "9.00000000")
	plantLedgerRow(t, pool, evalCall(11, "case", 21), "gpt-4o", "llm", at, 40, 4, "9.00000000")

	late, err := repo.GetEvaluationRunAnalytics(ctx, "00000000-0000-0000-0000-000000000001", evalID(1))
	require.NoError(t, err)
	require.Equal(t, faults.EvaluationCostSettling, late.Settlement.State)
	require.Nil(t, late.Settlement.BilledNanoUSD, "a missing row is not a cost of zero")
	require.EqualValues(t, 3, late.Settlement.ExpectedCalls)
	require.EqualValues(t, 2, late.Settlement.BilledCalls)
	require.Equal(t, faults.EvaluationCostSettled, late.JudgeSettlement.State)

	plantLedgerRow(t, pool, "exec-a", "gpt-4o", "llm", at, 40, 4, "0.00100000")
	settled, err := repo.GetEvaluationRunAnalytics(ctx, "00000000-0000-0000-0000-000000000001", evalID(1))
	require.NoError(t, err)
	require.Equal(t, faults.EvaluationCostSettled, settled.Settlement.State)
	require.EqualValues(t, 4_000_700, *settled.Settlement.BilledNanoUSD)
	require.Len(t, settled.ByCase, 1)
	row := settled.ByCase[0]
	require.EqualValues(t, 4_000_000, *row.AgentSettlement.BilledNanoUSD)
	require.EqualValues(t, 700, *row.JudgeSettlement.BilledNanoUSD)
	require.Len(t, row.ByAgent, 2)
	require.Equal(t, "Researcher", row.ByAgent[1].AgentName)
	require.EqualValues(t, 1, row.ByAgent[1].ToolCalls)
	require.Equal(t, row.Agent.LLMCalls, row.ByAgent[0].LLMCalls+row.ByAgent[1].LLMCalls)
	require.Equal(t, row.Agent.TotalTokens, row.ByAgent[0].TotalTokens+row.ByAgent[1].TotalTokens)
	require.Equal(t, *row.AgentSettlement.BilledNanoUSD, *row.ByAgent[0].BilledNanoUSD+*row.ByAgent[1].BilledNanoUSD)
}

// An agent run whose model calls never reached the request log used tokens, so
// its cost is unknown and not a settled zero.
func TestEvaluationRunWithUnloggedCallsReadsUnknown(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-3 * time.Minute)
	seedEvalRun(t, pool, 1, 4001, at.Add(-time.Minute))
	_, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.eval_runs SET finished_at = $1 WHERE id = '00000000-0000-0000-0000-000000000001'`, at.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, (&EvalRunsRepo{pool: pool}).RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21), "exec-a", ""))
	plantRunStep(t, pool, "exec-a", 1, "model_call", `{"input_tokens":100,"output_tokens":50}`, at)

	result, err := NewAnalyticsRepo(pool).GetEvaluationRunAnalytics(ctx, "00000000-0000-0000-0000-000000000001", evalID(1))
	require.NoError(t, err)
	require.True(t, result.Available)
	require.Equal(t, faults.EvaluationCostUnknown, result.Settlement.State)
	require.Equal(t, faults.EvaluationCostCallsMissing, result.Settlement.Reason)
	require.Nil(t, result.Settlement.BilledNanoUSD)
}
