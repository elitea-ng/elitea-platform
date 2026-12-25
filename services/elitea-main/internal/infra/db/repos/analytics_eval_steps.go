package repos

import (
	"context"
	"fmt"
	"math"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"
)

// The tools and the health of an evaluation run (issue 4144), from the steps
// its case runs recorded (elitea_runtime.run_steps, shared 0205). A run that
// answers its cases with a plain model call has no case runs, so it has
// neither.

// stepFigures are the columns of one group of steps (alias s). A step failed
// when its summary holds an error, the rule the scorecard follows
// (runtimeplane summaryError).
const stepFigures = `count(*)::bigint,
       count(*) FILTER (WHERE coalesce(s.summary->'error', 'null'::jsonb) NOT IN ('null'::jsonb, '""'::jsonb))::bigint,
       (avg(EXTRACT(EPOCH FROM (s.ended_at - s.started_at))) * 1000)::double precision`

// evaluationSteps reads the coverage, the tools and the health rows of the
// steps. $1 is the project: a step of another project is never read.
func evaluationSteps(
	ctx context.Context, q analyticsQuerier, project objectids.ProjectID, schema string, run objectids.ObjectID, found evalCaseRunSources,
	into *analytics.EvaluationRunAnalytics,
) error {
	if !found.caseRuns {
		return nil
	}
	present, err := checkRelations(ctx, q, "elitea_runtime.run_steps", "elitea_runtime.run_step_heads")
	if err != nil || !present {
		return err
	}
	executions := analytics.EvalCaseExecutionsSQL(schema, run, found.links)
	var coverage analytics.EvaluationStepCoverage
	if err := q.QueryRow(ctx, `
SELECT count(DISTINCT m.execution_id)::bigint, count(DISTINCT h.run_id)::bigint
FROM (`+executions+`) AS m
LEFT JOIN elitea_runtime.run_step_heads AS h ON h.run_id = m.execution_id AND h.project_id = $1`, project).
		Scan(&coverage.CaseRuns, &coverage.RecordedRuns); err != nil {
		return fmt.Errorf("analytics: evaluation step coverage: %w", err)
	}
	if coverage.CaseRuns == 0 {
		return nil
	}
	into.StepCoverage = &coverage

	ofRun := `
FROM elitea_runtime.run_steps AS s
WHERE EXISTS (SELECT 1 FROM elitea_runtime.run_step_heads h WHERE h.run_id = s.run_id AND h.project_id = $1)
  AND s.run_id IN (SELECT m.execution_id FROM (` + executions + `) AS m)
  AND s.kind `
	tools, err := q.Query(ctx, `
SELECT s.name, s.toolkit_id, coalesce(max(s.summary->>'toolkit_name'), ''), count(DISTINCT coalesce(s.actor_user_guid::text, s.actor_user_id::text))::bigint, `+stepFigures+ofRun+`= 'tool_call'
GROUP BY s.name, s.toolkit_id
ORDER BY count(*) DESC, s.name ASC, s.toolkit_id ASC`, project)
	if err != nil {
		return fmt.Errorf("analytics: evaluation tools: %w", err)
	}
	defer tools.Close()
	for tools.Next() {
		var row analytics.EvaluationToolFigures
		if err := tools.Scan(&row.ToolName, &row.ToolkitID, &row.ToolkitName, &row.Users, &row.Calls, &row.Errors, &row.AvgDurationMS); err != nil {
			return fmt.Errorf("analytics: evaluation tools scan: %w", err)
		}
		row.AvgDurationMS = tenth(row.AvgDurationMS)
		into.Tools = append(into.Tools, row)
	}
	if err := tools.Err(); err != nil {
		return fmt.Errorf("analytics: evaluation tools: %w", err)
	}

	kinds, err := q.Query(ctx, `
SELECT s.kind, `+stepFigures+ofRun+`IN ('tool_call', 'retrieval', 'delegation')
GROUP BY s.kind
ORDER BY array_position(ARRAY['tool_call', 'retrieval', 'delegation'], s.kind)`, project)
	if err != nil {
		return fmt.Errorf("analytics: evaluation events: %w", err)
	}
	defer kinds.Close()
	for kinds.Next() {
		var row analytics.EvaluationEventFigures
		if err := kinds.Scan(&row.EventType, &row.Total, &row.Errors, &row.AvgDurationMS); err != nil {
			return fmt.Errorf("analytics: evaluation events scan: %w", err)
		}
		row.AvgDurationMS, row.ErrorRate = tenth(row.AvgDurationMS), ratePercent(row.Errors, row.Total)
		into.Health = append(into.Health, row)
	}
	if err := kinds.Err(); err != nil {
		return fmt.Errorf("analytics: evaluation events: %w", err)
	}
	return nil
}

// modelCallHealth is the health of the model calls, from the figures the run
// already has: the request log records a refused call, the steps do not.
func modelCallHealth(agent, judge analytics.UsageFigures) []analytics.EvaluationEventFigures {
	out := []analytics.EvaluationEventFigures{}
	for _, role := range []struct {
		event   string
		figures analytics.UsageFigures
	}{{"agent_model_call", agent}, {"judge_model_call", judge}} {
		if role.figures.LLMCalls > 0 {
			out = append(out, analytics.EvaluationEventFigures{
				EventType: role.event, Total: role.figures.LLMCalls, Errors: role.figures.Errors,
				ErrorRate: ratePercent(role.figures.Errors, role.figures.LLMCalls), AvgDurationMS: role.figures.AvgDurationMS,
			})
		}
	}
	return out
}

// tenth rounds to one decimal, as the other latencies are.
func tenth(value float64) float64 { return math.Round(value*10) / 10 }
