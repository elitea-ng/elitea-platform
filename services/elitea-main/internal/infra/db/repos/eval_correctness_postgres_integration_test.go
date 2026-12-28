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

// Agent Evaluation correctness against a real migrated schema: the headline
// rule a run was started under (issue 4146), the limit a run could not check
// (issue 4143), and the budget refusal at run start (issue 4160).

func (f evalRunFixture) seedWeightedHumanDimension(t *testing.T, name string, weight int) string {
	t.Helper()
	response := callEvalRoute(t, f.router, http.MethodPost, "/eval_dimensions/prompt_lib/00000000-0000-0000-0000-000000000001",
		fmt.Sprintf(`{"name":%q,"description":"d","tier":"project","application_id":null,`+
			`"allowed_engines":["human"],"scale_type":"ordinal","scale_min":1,"scale_max":5,`+
			`"polarity":"higher_better","default_weight":%d,"default_target":4,"default_target_operator":">=",`+
			`"code":"","return_contract":""}`, name, weight))
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var dimension evaluation.Dimension
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &dimension))
	return dimension.ID
}

// startTwoDimensionRun starts a run over two human dimensions and leaves every
// cell pending, finished the way the orchestrator leaves it.
func (f evalRunFixture) startTwoDimensionRun(t *testing.T, heavy, light string) evaluation.Run {
	t.Helper()
	body := fmt.Sprintf(`{"dataset_id":%q,"application_id":"00000000-0000-0000-0000-000000000900","application_version_id":%q,"dimension_ids":[%q,%q]}`,
		f.dataset, f.version.String(), heavy, light)
	response := callEvalRoute(t, f.router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", body)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var run evaluation.Run
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &run))
	ctx := context.Background()
	for _, caseID := range f.caseIDs {
		for _, dimensionID := range []string{heavy, light} {
			require.NoError(t, f.repo.SaveResult(ctx, "00000000-0000-0000-0000-000000000001", evaluation.RunResult{
				RunID: run.ID, DatasetCaseID: caseID, DimensionID: dimensionID,
				Status: evaluation.ResultStatusPendingHuman, Evidence: map[string]any{"output": "an answer"},
			}))
		}
	}
	_, err := f.repo.ClaimRun(ctx, "00000000-0000-0000-0000-000000000001", run.ID)
	require.NoError(t, err)
	require.NoError(t, f.repo.FinishRun(ctx, "00000000-0000-0000-0000-000000000001", run.ID, evaluation.RunStatusFinished, nil, ""))
	return run
}

// A human score moves the headline by the rule the run was started under: a
// new run weights the dimensions per case (heavy 100 at weight 3, light 0 at
// weight 1 reads 75), a run stored before the rule keeps the flat mean (50).
func TestEvalHumanScoreHeadlineFollowsTheRunsRule(t *testing.T) {
	fixture := newEvalRunFixture(t)
	router := humanScoreRouter(fixture)
	heavy := fixture.seedWeightedHumanDimension(t, "Heavy", 3)
	light := fixture.seedWeightedHumanDimension(t, "Light", 1)
	ctx := context.Background()

	score := func(run evaluation.Run) *float64 {
		path := "/eval_human_scores/prompt_lib/00000000-0000-0000-0000-000000000001/" + run.ID
		for dimension, value := range map[string]float64{heavy: 5, light: 1} {
			response := callEvalRoute(t, router, http.MethodPost, path, scoreBody(fixture.caseIDs[0], dimension, value, ""))
			require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
		}
		return fixture.readRun(t, run.ID).HeadlineScore
	}

	current := fixture.startTwoDimensionRun(t, heavy, light)
	require.Equal(t, evaluation.HeadlineRuleWeighted, fixture.readRun(t, current.ID).Snapshot.HeadlineRule,
		"a run started now is marked with the rule that applies to it")
	got := score(current)
	require.NotNil(t, got)
	require.Equal(t, 75.0, *got, "weighted per case")

	older := fixture.startTwoDimensionRun(t, heavy, light)
	_, err := fixture.pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.eval_runs SET snapshot = snapshot - 'headline_rule' WHERE id = $1::uuid`, older.ID)
	require.NoError(t, err)
	got = score(older)
	require.NotNil(t, got)
	require.Equal(t, 50.0, *got, "a run with no rule keeps the flat mean it was stored with")
}

// The limit a run could not check is stored and read back; nothing else sets it.
func TestEvalRunRecordsALimitItCouldNotCheck(t *testing.T) {
	fixture := newEvalRunFixture(t)
	router := humanScoreRouter(fixture)
	run := fixture.startHumanRun(t, router, fixture.seedHumanDimension(t))
	ctx := context.Background()

	require.Empty(t, fixture.readRun(t, run.ID).LimitUnchecked)
	require.NoError(t, fixture.repo.MarkLimitUnchecked(ctx, "00000000-0000-0000-0000-000000000001", run.ID, evaluation.LimitReachedCost))
	got := fixture.readRun(t, run.ID)
	require.Equal(t, evaluation.LimitReachedCost, got.LimitUnchecked)
	require.Empty(t, got.LimitReached, "an unchecked limit is not a reached one")
}

// A run start is refused only when the project's budget is ENFORCED and the
// month's spend has reached it: unlimited, under the limit, no row and a spend
// of another month all start.
func TestProjectBudgetExhaustedReadsTheEnforcedBudgetOfThisMonth(t *testing.T) {
	fixture := newEvalRunFixture(t)
	ctx := context.Background()
	exhausted := func() bool {
		got, err := fixture.repo.ProjectBudgetExhausted(ctx, "00000000-0000-0000-0000-000000000001")
		require.NoError(t, err)
		return got
	}
	require.False(t, exhausted(), "a project with no budget row has no cap")

	_, err := fixture.pool.Exec(ctx, `
INSERT INTO gateway.project_budget (project_id, is_unlimited, hard_limit_usd)
VALUES ('00000000-0000-0000-0000-000000000001', false, 0.11)
ON CONFLICT (project_id) DO UPDATE SET is_unlimited = false, hard_limit_usd = 0.11`)
	require.NoError(t, err)
	require.False(t, exhausted(), "an enforced budget with no spend is not used up")

	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	accrue := func(start time.Time, cost string) {
		_, err := fixture.pool.Exec(ctx, `
INSERT INTO gateway.llm_budget_accumulators (project_id, scope, scope_id, period_start, period_end, accumulated_cost)
VALUES ('00000000-0000-0000-0000-000000000001', 'project', '00000000-0000-0000-0000-000000000001', $1::timestamptz, $1::timestamptz + interval '1 month', $2::numeric)
ON CONFLICT (scope, scope_id, period_start) DO UPDATE SET accumulated_cost = EXCLUDED.accumulated_cost`, start, cost)
		require.NoError(t, err)
	}
	accrue(month.AddDate(0, -1, 0), "5.00")
	require.False(t, exhausted(), "last month's spend does not count")
	accrue(month, "0.10")
	require.False(t, exhausted(), "under the limit")
	accrue(month, "0.2178")
	require.True(t, exhausted(), "198% of an enforced $0.11 limit")

	_, err = fixture.pool.Exec(ctx, `UPDATE gateway.project_budget SET is_unlimited = true WHERE project_id = '00000000-0000-0000-0000-000000000001'`)
	require.NoError(t, err)
	require.False(t, exhausted(), "an unlimited budget admits every call")
}

// FinishRun stores the headline by the run's own rule. Two dimensions, weights
// 3 and 1, scored 100 and 0 on one case: a run with the weighted rule finishes
// at 75, a run without it at the flat 50 (issue 4146).
func TestEvalFinishRunStoresTheHeadlineByTheRunsRule(t *testing.T) {
	fixture := newEvalRunFixture(t)
	heavy := fixture.seedWeightedHumanDimension(t, "Heavy", 3)
	light := fixture.seedWeightedHumanDimension(t, "Light", 1)
	ctx := context.Background()

	finish := func(run evaluation.Run) *float64 {
		for dimension, score := range map[string]float64{heavy: 100, light: 0} {
			require.NoError(t, fixture.repo.SaveResult(ctx, "00000000-0000-0000-0000-000000000001", evaluation.RunResult{
				RunID: run.ID, DatasetCaseID: fixture.caseIDs[0], DimensionID: dimension,
				Status: evaluation.ResultStatusOK, NativeScore: &score, NormalizedScore: &score,
			}))
		}
		_, err := fixture.repo.ClaimRun(ctx, "00000000-0000-0000-0000-000000000001", run.ID)
		require.NoError(t, err)
		require.NoError(t, fixture.repo.FinishRun(ctx, "00000000-0000-0000-0000-000000000001", run.ID, evaluation.RunStatusFinished, nil, ""))
		return fixture.readRun(t, run.ID).HeadlineScore
	}
	start := func() evaluation.Run {
		body := fmt.Sprintf(`{"dataset_id":%q,"application_id":"00000000-0000-0000-0000-000000000900","application_version_id":%q,"dimension_ids":[%q,%q]}`,
			fixture.dataset, fixture.version.String(), heavy, light)
		response := callEvalRoute(t, fixture.router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", body)
		require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
		var run evaluation.Run
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &run))
		return run
	}

	got := finish(start())
	require.NotNil(t, got)
	require.Equal(t, 75.0, *got, "a run started now finishes with the weighted headline")

	older := start()
	_, err := fixture.pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.eval_runs SET snapshot = snapshot - 'headline_rule' WHERE id = $1::uuid`, older.ID)
	require.NoError(t, err)
	got = finish(older)
	require.NotNil(t, got)
	require.Equal(t, 50.0, *got, "a run with no rule finishes with the flat mean")
}
