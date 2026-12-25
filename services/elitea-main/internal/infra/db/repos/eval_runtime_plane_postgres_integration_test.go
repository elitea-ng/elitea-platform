package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
)

// The runtime_plane execution mode against a REAL migrated tenant schema
// (tenant/0246): the suite's mode and controls, the run that freezes them, and
// the attribution of a case's agent run to its evaluation run.

func decodeSuite(t *testing.T, body []byte) evaluation.Suite {
	t.Helper()
	var suite evaluation.Suite
	require.NoError(t, json.Unmarshal(body, &suite))
	return suite
}

func TestEvalSuiteRuntimePlaneControlsRoundTripAndAreRefusedOnPredictBlocking(t *testing.T) {
	fixture := newEvalRunFixture(t)
	router := humanScoreRouter(fixture)

	created := callEvalRoute(t, router, http.MethodPost, "/eval_suites/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"name":"Agent runs","execution_mode":"runtime_plane","step_limit_per_case":12,`+
			`"time_limit_per_case_seconds":90,"store_tool_outputs":false}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	suite := decodeSuite(t, created.Body.Bytes())
	require.Equal(t, evaluation.ExecutionModeRuntimePlane, suite.ExecutionMode)
	require.NotNil(t, suite.StepLimitPerCase)
	require.Equal(t, 12, *suite.StepLimitPerCase)
	require.Equal(t, 90, *suite.TimeLimitPerCaseSeconds)
	require.False(t, suite.KeepsToolOutputs())

	// A suite that says nothing keeps predict_blocking and keeps tool outputs.
	plain := callEvalRoute(t, router, http.MethodPost, "/eval_suites/prompt_lib/00000000-0000-0000-0000-000000000001", `{"name":"Plain"}`)
	require.Equal(t, http.StatusCreated, plain.Code, plain.Body.String())
	plainSuite := decodeSuite(t, plain.Body.Bytes())
	require.Equal(t, evaluation.ExecutionModePredictBlocking, plainSuite.ExecutionMode)
	require.Nil(t, plainSuite.StepLimitPerCase)
	require.True(t, plainSuite.KeepsToolOutputs())

	// The controls mean nothing for predict_blocking: the handler refuses them,
	// and so does the table when something bypasses the handler.
	refused := callEvalRoute(t, router, http.MethodPost, "/eval_suites/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"name":"Wrong","step_limit_per_case":3}`)
	require.Equal(t, http.StatusBadRequest, refused.Code, refused.Body.String())
	_, err := fixture.pool.Exec(context.Background(),
		`INSERT INTO p_00000000000000000000000000000001.eval_suites (name, step_limit_per_case) VALUES ('bypass', 3)`)
	require.Error(t, err, "the table stored a step limit on a predict_blocking suite")

	// Switching a suite back to predict_blocking while keeping the controls is
	// refused; clearing them is accepted.
	update := callEvalRoute(t, router, http.MethodPut, "/eval_suite/prompt_lib/00000000-0000-0000-0000-000000000001/"+suite.ID,
		`{"name":"Agent runs","execution_mode":"predict_blocking","step_limit_per_case":12}`)
	require.Equal(t, http.StatusBadRequest, update.Code, update.Body.String())
	update = callEvalRoute(t, router, http.MethodPut, "/eval_suite/prompt_lib/00000000-0000-0000-0000-000000000001/"+suite.ID,
		`{"name":"Agent runs","execution_mode":"predict_blocking"}`)
	require.Equal(t, http.StatusOK, update.Code, update.Body.String())
	require.Nil(t, decodeSuite(t, update.Body.Bytes()).StepLimitPerCase)
}

func TestEvalRunStartFreezesTheExecutionMode(t *testing.T) {
	fixture := newEvalRunFixture(t)
	router := humanScoreRouter(fixture)
	dimensionID := fixture.seedAIDimension(t)

	created := callEvalRoute(t, router, http.MethodPost, "/eval_suites/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"name":"Agent runs","execution_mode":"runtime_plane","step_limit_per_case":8,"time_limit_per_case_seconds":60}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	suite := decodeSuite(t, created.Body.Bytes())

	start := func(extra string) evaluation.Run {
		body := fmt.Sprintf(`{"dataset_id":%q,"application_id":"00000000-0000-0000-0000-000000000900","application_version_id":%q,"dimension_ids":[%q]%s}`,
			fixture.dataset, fixture.version.String(), dimensionID, extra)
		response := callEvalRoute(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", body)
		require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
		var run evaluation.Run
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &run))
		return fixture.readRun(t, run.ID)
	}

	bySuite := start(fmt.Sprintf(`,"suite_id":%q`, suite.ID))
	require.Equal(t, evaluation.ExecutionModeRuntimePlane, bySuite.ExecutionMode)
	require.NotNil(t, bySuite.Snapshot.Limits)
	require.Equal(t, 8, *bySuite.Snapshot.Limits.StepLimitPerCase)
	require.Equal(t, 60, *bySuite.Snapshot.Limits.TimeLimitPerCaseSeconds)

	// The start may override the suite, and the run then carries no control
	// that it cannot enforce.
	overridden := start(fmt.Sprintf(`,"suite_id":%q,"execution_mode":"predict_blocking"`, suite.ID))
	require.Equal(t, evaluation.ExecutionModePredictBlocking, overridden.ExecutionMode)
	require.Nil(t, overridden.Snapshot.Limits.StepLimitPerCase)

	// Nothing set: nothing changes silently.
	require.Equal(t, evaluation.ExecutionModePredictBlocking, start("").ExecutionMode)
	require.Equal(t, evaluation.ExecutionModeRuntimePlane, start(`,"execution_mode":"runtime_plane"`).ExecutionMode)

	// A runtime_plane run executes the agent, so it needs one.
	noApp := fmt.Sprintf(`{"dataset_id":%q,"application_version_id":%q,"dimension_ids":[%q],"execution_mode":"runtime_plane"}`,
		fixture.dataset, fixture.version.String(), dimensionID)
	require.Equal(t, http.StatusBadRequest,
		callEvalRoute(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", noApp).Code)
}

// The worker signs a case's model calls with the runtime execution id, not with
// `eval:<run>:case:<case>`. The recorded execution is what attributes them, so
// the run limits and the consumption card count an agent run's spend.
func TestEvaluationUsageAttributesTheCaseRunsExecution(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewAnalyticsRepo(pool)
	runs := &EvalRunsRepo{pool: pool}
	ctx := context.Background()
	now := time.Now().UTC()

	plantModelPrice(t, pool, "openai", "gpt-4o", "1.00000000", "1.00000000")
	seedEvalRun(t, pool, 1, 4001, now.Add(-time.Minute))
	seedEvalRun(t, pool, 2, 4001, now.Add(-time.Minute))

	require.NoError(t, runs.RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21), "exec-a", "00000000-0000-4000-8000-000000000001"))
	require.NoError(t, runs.RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21), "exec-a", ""), "recording twice is idempotent")
	require.NoError(t, runs.RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(22), "exec-b", ""))

	plantRunCall(t, pool, 1, 7, "exec-a", now, "gpt-4o", 200, 100, 50)
	plantRunCall(t, pool, 1, 7, "exec-a", now, "gpt-4o", 200, 200, 50)
	plantRunCall(t, pool, 1, 7, "exec-b", now, "gpt-4o", 200, 1000, 0)
	plantRunCall(t, pool, 1, 7, evalCall(1, "judge", 21), now, "gpt-4o", 200, 30, 5)
	plantRunCall(t, pool, 1, 7, "exec-other", now, "gpt-4o", 200, 9999, 9999)

	whole, err := repo.EvaluationUsage(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), "")
	require.NoError(t, err)
	require.EqualValues(t, 150+250+1000, whole.Tokens, "both executions, not the judge (issue 4156) and not another run's execution")

	one, err := repo.EvaluationUsage(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21))
	require.NoError(t, err)
	require.EqualValues(t, 150+250, one.Tokens, "case 21 is its execution, not its judge (issue 4156) and not case 22's")

	other, err := repo.EvaluationUsage(ctx, "00000000-0000-0000-0000-000000000001", evalID(2), "")
	require.NoError(t, err)
	require.EqualValues(t, 0, other.Tokens, "run 2 recorded no execution")

	analytics, err := repo.GetEvaluationRunAnalytics(ctx, "00000000-0000-0000-0000-000000000001", evalID(1))
	require.NoError(t, err)
	require.True(t, analytics.Available)
	require.EqualValues(t, 3, analytics.Agent.LLMCalls, "the agent role is the runtime executions")
	require.EqualValues(t, 1, analytics.Judge.LLMCalls)
	require.EqualValues(t, 4, analytics.Totals.LLMCalls)
	require.Len(t, analytics.ByCase, 2)
	require.Equal(t, evalID(21), analytics.ByCase[0].CaseID)
	require.EqualValues(t, 2, analytics.ByCase[0].Agent.LLMCalls)
	require.EqualValues(t, 1, analytics.ByCase[0].Judge.LLMCalls)
	require.Equal(t, evalID(22), analytics.ByCase[1].CaseID)
	require.EqualValues(t, 1, analytics.ByCase[1].Agent.LLMCalls)
}

// Executions linked to a case's root run (run chain continuations) are the
// case's too: their calls count toward the case, the run and its limits.
func TestEvaluationUsageAttributesLinkedExecutionsOfTheCase(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo := NewAnalyticsRepo(pool)
	runs := &EvalRunsRepo{pool: pool}
	ctx := context.Background()
	now := time.Now().UTC()

	plantModelPrice(t, pool, "openai", "gpt-4o", "1.00000000", "1.00000000")
	seedEvalRun(t, pool, 1, 4001, now.Add(-time.Minute))
	const root, child = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	require.NoError(t, runs.RecordCaseRun(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21), root, ""))
	_, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.run_chains (root_execution_id, project_id, owner_user_id, conversation_uuid, origin,
  grant_id, grant_json, max_continuations, deadline, last_execution_id)
VALUES ($1, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', gen_random_uuid(), 'cloud', gen_random_uuid(), '{}', 1, now() + interval '1 hour', $2)`, root, child)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
INSERT INTO elitea_runtime.run_chain_links (execution_id, root_execution_id, continuation_index, kind)
VALUES ($1, $1, 0, 'root'), ($2, $1, 1, 'step_limit')`, root, child)
	require.NoError(t, err)

	plantRunCall(t, pool, 1, 7, root, now, "gpt-4o", 200, 100, 0)
	plantRunCall(t, pool, 1, 7, child, now, "gpt-4o", 200, 300, 0)

	one, err := repo.EvaluationUsage(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21))
	require.NoError(t, err)
	require.EqualValues(t, 400, one.Tokens, "the root run and its continuation")
	whole, err := repo.EvaluationUsage(ctx, "00000000-0000-0000-0000-000000000001", evalID(1), "")
	require.NoError(t, err)
	require.EqualValues(t, 400, whole.Tokens)

	analytics, err := repo.GetEvaluationRunAnalytics(ctx, "00000000-0000-0000-0000-000000000001", evalID(1))
	require.NoError(t, err)
	require.EqualValues(t, 2, analytics.Agent.LLMCalls)
	require.Len(t, analytics.ByCase, 1)
	require.EqualValues(t, 2, analytics.ByCase[0].Agent.LLMCalls)
}

// The cross-project cost estimate names an agent run's calls `eval:<run>:case:`
// through eval_case_runs, so it no longer misses agent-run spend.
func TestCostEstimateIncludesAgentRunEvaluationSpend(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	now := time.Now().UTC()
	router := costAttributionRouter(pool, now)
	runs := &EvalRunsRepo{pool: pool}

	plantModelPrice(t, pool, "openai", "gpt-4o", "1.00000000", "1.00000000")
	seedEvalRun(t, pool, 1, 4001, now.Add(-time.Minute))
	require.NoError(t, runs.RecordCaseRun(context.Background(), "00000000-0000-0000-0000-000000000001", evalID(1), evalID(21), "exec-agent", ""))
	plantRunCall(t, pool, 1, 7, "exec-agent", now, "gpt-4o", 200, 100, 50)
	plantRunCall(t, pool, 1, 7, evalCall(1, "judge", 21), now, "gpt-4o", 200, 30, 5)

	evaluation, ok := costAttributionEstimate(t, router, now)["evaluation"].(map[string]any)
	require.True(t, ok)
	wantCostAttributionNumber(t, evaluation["totals"].(map[string]any), "calls", "2")
	wantCostAttributionNumber(t, evaluation["agent"].(map[string]any), "calls", "1")
	wantCostAttributionNumber(t, evaluation["judge"].(map[string]any), "calls", "1")
	wantCostAttributionNumber(t, evaluation, "runs", "1")
}
