package guidswitch

// The parts of story #4680 (evaluation and monitoring) that the list cannot say.
//
//   - mapDeletedEvaluationObjects (the map step) gives a GUID to the datasets,
//     cases, dimensions, suites and runs that are gone and that a stored result
//     still names. A scorecard joins the scores of a run with the cases and the
//     dimensions its snapshot names, and a case may be deleted after the run. If
//     such a number became empty, the scores of two deleted cases would be one.
//   - evaluationMarksStep (Options.Before) clears the marks of a scheduled
//     evaluation whose version is gone. The table wants the version, its digest and
//     the times of the suites together or not at all.
//   - evaluationCallsStep (Options.After) rewrites the text that names the run and
//     the case of a model call, "eval:<run>:case:<case>", in the tables of the
//     gateway. The cost of a run is read by that text.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// evaluationSource is one place that names evaluation objects: SQL that gives the
// numbers as text. $schema is the schema of the project, $1 its number.
type evaluationSource struct {
	kind  string
	table string // the table that must exist; $schema is the schema
	sql   string
}

func evaluationSources() []evaluationSource {
	const (
		gates     = "elitea_lifecycle.release_gates"
		gateRuns  = "elitea_lifecycle.release_gate_runs"
		suites    = "elitea_lifecycle.release_gate_suites"
		scheduled = "elitea_lifecycle.scheduled_evaluations"
	)
	path := func(kind, table, column, jsonPath, where string) evaluationSource {
		return evaluationSource{kind, table, `SELECT jsonb_path_query(` + column + `, '` + jsonPath + `') #>> '{}' FROM ` + table + where}
	}
	keys := func(kind, table, column, inner, where string) evaluationSource {
		return evaluationSource{kind, table, `SELECT jsonb_object_keys(CASE WHEN jsonb_typeof(` + column + inner + `) = 'object' THEN ` + column + inner + ` END) FROM ` + table + where}
	}
	plain := func(kind, table, column, where string) evaluationSource {
		return evaluationSource{kind, table, `SELECT ` + column + `::text FROM ` + table + where}
	}
	const ofProject = ` WHERE tenant_project_id = $1`
	const anyProject = ` WHERE $1::bigint IS NOT NULL`
	gateRun := func(kind, column string) evaluationSource {
		return evaluationSource{kind, gateRuns, `SELECT run.` + column + `::text FROM ` + gateRuns + ` AS run JOIN ` + gates + ` AS gate ON gate.id = run.gate_id WHERE gate.tenant_project_id = $1`}
	}
	out := []evaluationSource{
		plain(KindEvalDatasetCase, "$schema.eval_case_runs", "dataset_case_id", anyProject),
		path(KindEvalDatasetCase, "$schema.eval_runs", "snapshot", "$.cases[*].id", anyProject),
		path(KindEvalDatasetCase, "$schema.eval_runs", "snapshot", "$.suite_overrides.excluded_cases[*]", anyProject),
		path(KindEvalDatasetCase, gates, "outcome", "$[*].regressed_cases[*].case_id", ofProject),
		path(KindEvalDatasetCase, gates, "failures", "$[*].cases[*].case_id", ofProject),

		keys(KindEvalDimension, "$schema.eval_runs", "snapshot", " -> 'dimensions'", anyProject),
		path(KindEvalDimension, "$schema.eval_runs", "snapshot", "$.bindings[*].dimension_id", anyProject),
		path(KindEvalDimension, "$schema.eval_runs", "snapshot", "$.suite_overrides.dimensions[*]", anyProject),
		keys(KindEvalDimension, "$schema.monitoring_turn_results", "dimension_scores", "", anyProject),
		path(KindEvalDimension, suites, "criteria", "$[*].dimension_id", ofProject),
		path(KindEvalDimension, gates, "suites", "$[*].criteria[*].dimension_id", ofProject),
		path(KindEvalDimension, gates, "outcome", "$[*].criteria[*].dimension_id", ofProject),
		path(KindEvalDimension, gates, "outcome", "$[*].regressed_cases[*].dimension_ids[*]", ofProject),
		path(KindEvalDimension, gates, "failures", "$[*].dimension_id", ofProject),
		path(KindEvalDimension, gates, "failures", "$[*].cases[*].dimension_ids[*]", ofProject),

		path(KindEvalSuite, "$schema.eval_runs", "snapshot", "$.suite_id", anyProject),

		plain(KindEvalDataset, suites, "dataset_id", ofProject),
		gateRun(KindEvalDataset, "dataset_id"),
		path(KindEvalDataset, gates, "suites", "$[*].dataset_id", ofProject),
		path(KindEvalDataset, gates, "outcome", "$[*].dataset_id", ofProject),
		path(KindEvalDataset, gates, "failures", "$[*].dataset_id", ofProject),
		keys(KindEvalDataset, scheduled, "suite_scores", "", ofProject),

		gateRun(KindEvalRun, "eval_run_id"),
		path(KindEvalRun, gates, "failures", "$[*].eval_run_id", ofProject),
		plain(KindEvalRun, scheduled, "unnest(run_ids)", ofProject),
		plain(KindEvalRun, "$schema.monitoring_runs", "live_eval_run_id", anyProject),
	}
	for _, table := range []string{"$schema.eval_results", "$schema.eval_human_scores"} {
		out = append(out, plain(KindEvalDatasetCase, table, "dataset_case_id", anyProject), plain(KindEvalDimension, table, "dimension_id", anyProject))
	}
	return out
}

func mapDeletedEvaluationObjects(ctx context.Context, tx pgx.Tx, schema string, project int64, detail map[string]any) error {
	expand := sqlCtx{project: project, schema: schema}
	for _, source := range evaluationSources() {
		table := expand.expand(source.table)
		if exists, err := tableExists(ctx, tx, table); err != nil {
			return err
		} else if !exists {
			continue
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT $2, $1::bigint, number::bigint, gen_random_uuid()
  FROM (SELECT DISTINCT number FROM (`+expand.expand(source.sql)+`) AS named(number) WHERE number ~ '^[1-9][0-9]{0,17}$') AS numbers
ON CONFLICT DO NOTHING`, project, source.kind)
		if err != nil {
			return fmt.Errorf("map the deleted objects (%s) that %s names: %w", source.kind, table, err)
		}
		if n := tag.RowsAffected(); n > 0 {
			key := "deleted " + source.kind
			before, _ := detail[key].(int64)
			detail[key] = before + n
		}
	}
	return nil
}

/* ── scheduled evaluations ─────────────────────────────────────────────── */

const scheduledEvaluationsTable = "elitea_lifecycle.scheduled_evaluations"

type evaluationMarksStep struct{}

// Name implements Step.
func (evaluationMarksStep) Name() string { return "evaluation-marks" }

// Units implements Step.
func (evaluationMarksStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: scheduledEvaluationsTable, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, scheduledEvaluationsTable); err != nil || !exists {
			return map[string]any{"cleared": 0}, err
		}
		tag, err := tx.Exec(ctx, `
UPDATE `+scheduledEvaluationsTable+` AS s
   SET scored_version_id = NULL, scored_digest = NULL, suite_scores = '{}'::jsonb
 WHERE s.scored_version_id IS NOT NULL
   AND NOT EXISTS (SELECT 1 FROM elitea_switch.guid_map AS m
                    WHERE m.kind = '`+KindAgentVersion+`' AND m.project_id = s.tenant_project_id AND m.old_id = s.scored_version_id)`)
		if err != nil {
			return nil, fmt.Errorf("guidswitch: clear the scheduled evaluations of versions that are gone: %w", err)
		}
		return map[string]any{"cleared": tag.RowsAffected()}, nil
	}}}, nil
}

/* ── the model calls of a run ──────────────────────────────────────────── */

// evaluationCallTables are the tables of the gateway that keep the execution id
// of a model call beside the project.
var evaluationCallTables = []string{"gateway.llm_request_logs", "gateway.llm_usage_events", "gateway.guardrail_verdicts"}

type evaluationCallsStep struct{}

// Name implements Step.
func (evaluationCallsStep) Name() string { return "evaluation-calls" }

// Units implements Step: one unit for each table.
func (evaluationCallsStep) Units(context.Context, *Env) ([]Unit, error) {
	var units []Unit
	for _, table := range evaluationCallTables {
		units = append(units, Unit{Key: table, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
				return map[string]any{"rewritten": 0}, err
			}
			// The project column is a GUID by now; the map still has the numbers. A
			// call of a run or a case that is gone keeps its text: nobody can open the
			// run, and the text still says that the call was one of an evaluation.
			tag, err := tx.Exec(ctx, `
UPDATE `+table+` AS call
   SET execution_id = 'eval:' || run.guid::text || ':' || split_part(call.execution_id, ':', 3) || ':' || item.guid::text
  FROM elitea_switch.guid_map AS project, elitea_switch.guid_map AS run, elitea_switch.guid_map AS item
 WHERE call.execution_id ~ '^eval:[1-9][0-9]{0,17}:(case|judge):[1-9][0-9]{0,17}$'
   AND project.kind = '`+KindProject+`' AND project.guid = call.project_id
   AND run.kind = '`+KindEvalRun+`' AND run.project_id = project.old_id AND run.old_id::text = split_part(call.execution_id, ':', 2)
   AND item.kind = '`+KindEvalDatasetCase+`' AND item.project_id = project.old_id AND item.old_id::text = split_part(call.execution_id, ':', 4)`)
			if err != nil {
				return nil, fmt.Errorf("guidswitch: name the evaluation calls of %s by GUID: %w", table, err)
			}
			return map[string]any{"rewritten": tag.RowsAffected()}, nil
		}})
	}
	return units, nil
}
