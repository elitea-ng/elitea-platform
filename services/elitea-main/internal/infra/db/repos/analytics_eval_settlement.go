package repos

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"
)

// The rows the settled cost and the per-agent usage of an evaluation run are
// computed from (analytics.SettleEvaluation). These reads select the run's rows
// by the ids and the lifetime the figures use, so the parts add up to them.

// evaluationSettlement reads the rows and settles them. ids is the run's id
// predicate (evaluationIDs); args are $1 the project, $2 the escaped prefix of
// the run, $3 and $4 its lifetime.
func evaluationSettlement(
	ctx context.Context, q analyticsQuerier, schema string, run objectids.ObjectID, found evalCaseRunSources, prices bool,
	finishedAt *time.Time, args ...any,
) (analytics.EvaluationDetail, error) {
	rows := analytics.EvaluationRows{FinishedAt: finishedAt, Cases: map[string]string{}}
	if err := q.QueryRow(ctx, `SELECT now()`).Scan(&rows.Now); err != nil {
		return analytics.EvaluationDetail{}, fmt.Errorf("analytics: settlement clock: %w", err)
	}
	ids := evaluationIDs(schema, run, found)
	var err error
	if rows.Calls, err = settlementCalls(ctx, q, ids, prices, args...); err != nil {
		return analytics.EvaluationDetail{}, err
	}
	ledger, err := columnPresent(ctx, q, "gateway", "llm_usage_events", "execution_id")
	if err != nil {
		return analytics.EvaluationDetail{}, err
	}
	rows.LedgerMissing = !ledger
	if ledger {
		if rows.Bills, err = settlementBills(ctx, q, ids, args...); err != nil {
			return analytics.EvaluationDetail{}, err
		}
	}
	if found.caseRuns {
		if err := settlementSteps(ctx, q, schema, run, found.links, args[0], &rows); err != nil {
			return analytics.EvaluationDetail{}, err
		}
	}
	return analytics.SettleEvaluation(rows), nil
}

func settlementCalls(ctx context.Context, q analyticsQuerier, ids string, prices bool, args ...any) ([]analytics.EvaluationCall, error) {
	rows, err := q.Query(ctx, figuresSource(figuresSources{prices: prices}, ids+lifetimeOnLog+inferenceRouteOnLog)+`
SELECT execution_id, provider, model, coalesce(user_id::text, ''), prompt_tokens, completion_tokens, `+errorPredicate+`,
       in_rate IS NULL AND out_rate IS NULL,
       coalesce(prompt_tokens::numeric * in_rate + completion_tokens::numeric * out_rate = 0, false)
FROM calls
ORDER BY occurred_at, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("analytics: settlement calls: %w", err)
	}
	defer rows.Close()
	var out []analytics.EvaluationCall
	for rows.Next() {
		var call analytics.EvaluationCall
		if err := rows.Scan(&call.ExecutionID, &call.Provider, &call.Model, &call.UserID, &call.PromptTokens, &call.CompletionTokens,
			&call.Failed, &call.Unpriced, &call.Free); err != nil {
			return nil, fmt.Errorf("analytics: settlement calls scan: %w", err)
		}
		out = append(out, call)
	}
	return out, rows.Err()
}

// settlementBills reads the ledger rows of the run's model calls. The ledger
// holds USD with eight decimals, so nano-USD is exact.
func settlementBills(ctx context.Context, q analyticsQuerier, ids string, args ...any) ([]analytics.EvaluationBill, error) {
	metered, err := columnPresent(ctx, q, "gateway", "llm_usage_events", "operation")
	if err != nil {
		return nil, err
	}
	modelCalls := ""
	if metered {
		modelCalls = `
  AND l.operation = 'llm'`
	}
	rows, err := q.Query(ctx, `
SELECT l.execution_id, l.provider, l.model, coalesce(l.user_id::text, ''), l.prompt_tokens, l.completion_tokens, (l.cost_usd * 1000000000)::bigint
FROM gateway.llm_usage_events AS l
WHERE l.project_id = $1 AND `+ids+lifetimeOnLog+modelCalls+`
ORDER BY l.occurred_at, l.event_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("analytics: settlement ledger: %w", err)
	}
	defer rows.Close()
	var out []analytics.EvaluationBill
	for rows.Next() {
		var row analytics.EvaluationBill
		if err := rows.Scan(&row.ExecutionID, &row.Provider, &row.Model, &row.UserID, &row.PromptTokens, &row.CompletionTokens,
			&row.NanoUSD); err != nil {
			return nil, fmt.Errorf("analytics: settlement ledger scan: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// settlementSteps reads which execution ran which case, and the model and tool
// steps of those executions.
func settlementSteps(
	ctx context.Context, q analyticsQuerier, schema string, run objectids.ObjectID, links bool, project any, into *analytics.EvaluationRows,
) error {
	executions := analytics.EvalCaseExecutionsSQL(schema, run, links)
	cases, err := q.Query(ctx, `SELECT m.execution_id, m.dataset_case_id::text FROM (`+executions+`) AS m`)
	if err != nil {
		return fmt.Errorf("analytics: settlement cases: %w", err)
	}
	for cases.Next() {
		var executionID, caseID string
		if err := cases.Scan(&executionID, &caseID); err != nil {
			cases.Close()
			return fmt.Errorf("analytics: settlement cases scan: %w", err)
		}
		into.Cases[executionID] = caseID
	}
	cases.Close()
	if err := cases.Err(); err != nil {
		return fmt.Errorf("analytics: settlement cases: %w", err)
	}

	present, err := checkRelations(ctx, q, "elitea_runtime.run_steps")
	if err != nil || !present {
		return err
	}
	number := func(key string) string {
		return `CASE WHEN jsonb_typeof(s.summary->'` + key + `') = 'number' THEN (s.summary->>'` + key + `')::numeric::bigint END`
	}
	rows, err := q.Query(ctx, `
SELECT s.run_id, s.kind = 'model_call', `+number("agent_depth")+`, coalesce(s.summary->>'agent_name', ''),
       coalesce(`+number("input_tokens")+`, 0), coalesce(`+number("output_tokens")+`, 0)
FROM elitea_runtime.run_steps AS s
WHERE EXISTS (SELECT 1 FROM elitea_runtime.run_step_heads h WHERE h.run_id = s.run_id AND h.project_id = $1)
  AND s.run_id IN (SELECT m.execution_id FROM (`+executions+`) AS m)
  AND s.kind IN ('model_call', 'tool_call', 'retrieval', 'delegation')
ORDER BY s.run_id, s.seq`, project)
	if err != nil {
		return fmt.Errorf("analytics: settlement steps: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			step  analytics.EvaluationStep
			depth *int64
		)
		if err := rows.Scan(&step.ExecutionID, &step.Model, &depth, &step.AgentName, &step.PromptTokens, &step.CompletionTokens); err != nil {
			return fmt.Errorf("analytics: settlement steps scan: %w", err)
		}
		if depth != nil {
			level := int(*depth)
			step.AgentDepth = &level
		}
		into.Steps = append(into.Steps, step)
	}
	return rows.Err()
}

// attachSettlement puts the settlement on the run's figures. A case the
// settlement has no row for made no call.
func attachSettlement(result *analytics.EvaluationRunAnalytics, detail analytics.EvaluationDetail) {
	result.Settlement, result.AgentSettlement, result.JudgeSettlement = &detail.Total, &detail.Agent, &detail.Judge
	for index := range result.ByCase {
		row := &result.ByCase[index]
		entry, found := detail.ByCase[row.CaseID]
		if !found {
			continue
		}
		row.AgentSettlement, row.JudgeSettlement, row.ByAgent = &entry.Agent, &entry.Judge, entry.ByAgent
	}
}

// attachSplits puts the billed cost on the rows by model and by user, and adds
// a row for a ledger row that names a model or a user no logged call has: it is
// part of the run's cost, so without it the tables would not add up. It runs
// before the names of the users are read.
func attachSplits(result *analytics.EvaluationRunAnalytics, detail analytics.EvaluationDetail) {
	models := map[analytics.ModelRef]bool{}
	for index := range result.ByModel {
		row := &result.ByModel[index]
		ref := analytics.ModelRef{Provider: row.Provider, Model: row.Model}
		models[ref] = true
		if entry, found := detail.ByModel[ref]; found {
			row.Settlement = &entry
		}
	}
	refs := slices.SortedFunc(maps.Keys(detail.ByModel), func(a, b analytics.ModelRef) int {
		return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Provider, b.Provider))
	})
	for _, ref := range refs {
		if !models[ref] {
			entry := detail.ByModel[ref]
			result.ByModel = append(result.ByModel, analytics.ModelFigures{Provider: ref.Provider, Model: ref.Model, Settlement: &entry})
		}
	}

	users := map[string]bool{}
	for index := range result.ByUser {
		row := &result.ByUser[index]
		users[row.UserID] = true
		if entry, found := detail.ByUser[row.UserID]; found {
			row.Settlement = &entry
		}
	}
	for _, id := range slices.Sorted(maps.Keys(detail.ByUser)) {
		if !users[id] {
			entry := detail.ByUser[id]
			result.ByUser = append(result.ByUser, analytics.UserFigures{UserID: id, Settlement: &entry})
		}
	}
}
