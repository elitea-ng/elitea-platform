package repos

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"
)

// The tables of the Analytics page of a run add up to the run, and the tools
// and the health come from the recorded steps (issue 4144).
func TestEvaluationRunTablesAddUpAndReadTheSteps(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	plantModelPrice(t, pool, "openai", "gpt-4o", "1.00000000", "1.00000000")
	seedEvalRun(t, pool, 1, 4001, at.Add(-time.Minute))
	exec(`UPDATE p_00000000000000000000000000000001.eval_runs SET finished_at = $1 WHERE id = '00000000-0000-0000-0000-000000000001'`, at.Add(time.Minute))
	runs := &EvalRunsRepo{pool: pool}
	require.NoError(t, runs.RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21), "exec-a", ""))
	require.NoError(t, runs.RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(22), "exec-b", ""))

	plantRunCall(t, pool, 1, 7, "exec-a", at, "gpt-4o", 200, 100, 50)
	plantRunCall(t, pool, 1, 8, "exec-a", at, "no-price", 200, 40, 4)
	plantRunCall(t, pool, 1, 7, evalCall(1, "judge", 21), at, "gpt-4o", 200, 30, 5)
	plantRunCall(t, pool, 1, 7, "exec-a", at, "", 403, 0, 0)
	exec(`UPDATE gateway.llm_request_logs SET cache_read_tokens = 60, cache_write_tokens = 10 WHERE prompt_tokens = 100`)
	exec(`UPDATE gateway.llm_request_logs SET user_id = NULL WHERE prompt_tokens = 30`)
	plantLedgerRow(t, pool, "exec-a", "gpt-4o", "llm", at, 100, 50, "0.00300000")
	plantLedgerRow(t, pool, "exec-a", "no-price", "llm", at, 40, 4, "0.00000100")
	plantLedgerRow(t, pool, evalCall(1, "judge", 21), "gpt-4o", "llm", at, 30, 5, "0.00000070")

	step := func(executionID string, seq int, kind, summary string) {
		t.Helper()
		exec(`
INSERT INTO elitea_runtime.run_steps
    (run_id, seq, step_id, generation, project_id, kind, actor, actor_user_guid, name, toolkit_id, started_at, ended_at, summary, prev_hash, hash)
VALUES ($1, $2, gen_random_uuid(), 1, 1, $3, 'user:00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000007', 'search', '7', $4::timestamptz, $4::timestamptz + interval '200 milliseconds', $5::jsonb,
        decode(repeat('00', 32), 'hex'), decode(repeat('01', 32), 'hex'))`, executionID, seq, kind, at, summary)
	}
	step("exec-a", 1, "tool_call", `{"toolkit_name":"Docs","error":null}`)
	step("exec-a", 2, "tool_call", `{"toolkit_name":"Docs","error":"refused"}`)
	step("exec-a", 3, "retrieval", `{"error":""}`)
	step("exec-other", 1, "tool_call", `{}`)
	exec(`INSERT INTO elitea_runtime.run_step_heads (run_id, project_id) VALUES ('exec-a', '00000000-0000-0000-0000-000000000001')`)

	result, err := NewAnalyticsRepo(pool).GetEvaluationRunAnalytics(ctx, "00000000-0000-0000-0000-000000000001", evalID(1))
	require.NoError(t, err)
	require.True(t, result.Available)
	require.EqualValues(t, 60, result.Totals.CacheReadTokens)
	require.EqualValues(t, 10, result.Totals.CacheWriteTokens)

	add := func(into *analytics.UsageFigures, row analytics.UsageFigures) {
		into.LLMCalls += row.LLMCalls
		into.TotalTokens += row.TotalTokens
		into.CacheReadTokens += row.CacheReadTokens
	}
	var models, users analytics.UsageFigures
	states := map[string]faults.Code{}
	for _, row := range result.ByModel {
		add(&models, row.UsageFigures)
		states[row.Model] = row.Settlement.State
	}
	names := map[string]bool{}
	for _, row := range result.ByUser {
		add(&users, row.UsageFigures)
		names[row.UserID] = true
	}
	for name, sum := range map[string]analytics.UsageFigures{"models": models, "users": users} {
		require.Equal(t, result.Totals.LLMCalls, sum.LLMCalls, name)
		require.Equal(t, result.Totals.TotalTokens, sum.TotalTokens, name)
		require.Equal(t, result.Totals.CacheReadTokens, sum.CacheReadTokens, name)
	}
	require.Equal(t, map[string]bool{"00000000-0000-0000-0000-000000000007": true, "00000000-0000-0000-0000-000000000008": true, "": true}, names)
	require.Equal(t, faults.EvaluationCostUnknown, states["no-price"], "a model with no price does not cost zero")
	require.Equal(t, faults.EvaluationCostSettled, states["gpt-4o"])
	require.Equal(t, faults.EvaluationCostUnknown, result.Settlement.State)

	require.Equal(t, &analytics.EvaluationStepCoverage{CaseRuns: 2, RecordedRuns: 1}, result.StepCoverage)
	require.Equal(t, []analytics.EvaluationToolFigures{{
		ToolName: "search", ToolkitID: "7", ToolkitName: "Docs", Calls: 2, Users: 1, Errors: 1, AvgDurationMS: 200,
	}}, result.Tools)
	require.Len(t, result.Health, 4)
	require.Equal(t, "agent_model_call", result.Health[0].EventType)
	require.EqualValues(t, 3, result.Health[0].Total)
	require.InDelta(t, 33.3, result.Health[0].ErrorRate, 0.01)
	require.Equal(t, "judge_model_call", result.Health[1].EventType)
	require.Equal(t, analytics.EvaluationEventFigures{EventType: "tool_call", Total: 2, Errors: 1, ErrorRate: 50, AvgDurationMS: 200}, result.Health[2])
	require.Equal(t, analytics.EvaluationEventFigures{EventType: "retrieval", Total: 1, AvgDurationMS: 200}, result.Health[3])

	// A run the request log no longer covers keeps its tools.
	exec(`UPDATE p_00000000000000000000000000000001.eval_runs SET created_at = now() - interval '200 days', finished_at = now() - interval '199 days' WHERE id = $1::uuid`, evalID(1))
	exec(`UPDATE elitea_runtime.schema_migrations SET applied_at = now() - interval '300 days'`)
	pruned, err := NewAnalyticsRepo(pool).GetEvaluationRunAnalytics(ctx, "00000000-0000-0000-0000-000000000001", evalID(1))
	require.NoError(t, err)
	require.Equal(t, analytics.UnavailableLogPruned, pruned.UnavailableReason)
	require.Nil(t, pruned.Totals)
	require.Len(t, pruned.Tools, 1)
}

// The list and the single read state the same verdict, from the same results
// (issue 4145).
func TestRunReadsStateTheVerdict(t *testing.T) {
	f := newEvalRunFixture(t)
	ctx := context.Background()
	run := f.startTwoDimensionRun(t, f.seedWeightedHumanDimension(t, "First", 1), f.seedWeightedHumanDimension(t, "Second", 1))

	read := func() evaluation.RunSummary {
		t.Helper()
		single, err := f.repo.GetRun(ctx, "00000000-0000-0000-0000-000000000001", run.ID)
		require.NoError(t, err)
		listed, err := f.repo.ListRuns(ctx, "00000000-0000-0000-0000-000000000001", evaluation.RunListFilter{})
		require.NoError(t, err)
		require.Len(t, listed, 1)
		require.NotNil(t, single.Summary)
		require.Equal(t, single.Summary, listed[0].Summary)
		return *single.Summary
	}
	waiting := read()
	require.Equal(t, faults.EvaluationVerdictNone, waiting.Verdict)
	require.Equal(t, len(f.caseIDs), waiting.Unscored)

	met, missed, score := true, false, 90.0
	for caseIndex, caseID := range f.caseIDs {
		for index, binding := range run.Snapshot.Bindings {
			target := &met
			if caseIndex == 0 && index == 0 {
				target = &missed
			}
			_, err := f.repo.RecordHumanScore(ctx, "00000000-0000-0000-0000-000000000001", evaluation.HumanScoreWrite{
				RunID: run.ID, DatasetCaseID: caseID, DimensionID: binding.DimensionID, NativeScore: 4, NormalizedScore: score, TargetMet: target,
			})
			require.NoError(t, err)
		}
	}
	scored := read()
	require.Equal(t, faults.EvaluationVerdictWarning, scored.Verdict)
	require.Equal(t, []faults.Code{faults.EvaluationVerdictReasonTargetsMissed}, scored.Reasons)
	require.Equal(t, len(f.caseIDs), scored.Cases)
	require.Equal(t, 1, scored.Missed)
	require.Equal(t, 1, scored.TargetsMissed)
	require.Equal(t, len(f.caseIDs)-1, scored.MetAllTargets)
}
