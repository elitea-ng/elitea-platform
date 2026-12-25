package guidswitch_test

// Evaluation and monitoring after the upgrade (epic #4672, story #4680). A
// database of the real migrations is seeded with runs, scores and gates, the
// switch runs, and the rows are read back.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The GUIDs of the runs go down while the numbers go up, and all three runs have
// the same time, so only the number says which one is the latest. Case 3 and
// dimension 9 are named by run 1 and are gone.
const evaluationRows = `
INSERT INTO p_1.eval_datasets (id, uuid, name) VALUES (1, 'd1000000-0000-4000-8000-000000000001', 'one'), (2, 'd1000000-0000-4000-8000-000000000002', 'two');
INSERT INTO p_2.eval_datasets (id, uuid, name) VALUES (1, 'd2000000-0000-4000-8000-000000000001', 'of project 2');
INSERT INTO p_1.eval_dataset_cases (id, uuid, dataset_id, input) VALUES
  (1, 'ca000000-0000-4000-8000-000000000001', 1, 'first'), (2, 'c0000000-0000-4000-8000-000000000002', 1, 'second');
INSERT INTO p_2.eval_dataset_cases (id, uuid, dataset_id, input) VALUES (1, 'ce000000-0000-4000-8000-000000000001', 1, 'x');
DELETE FROM p_1.eval_dimensions;
INSERT INTO p_1.eval_dimensions (id, uuid, name, allowed_engines, scale_type, scale_min, scale_max, polarity) VALUES
  (4, 'd4000000-0000-4000-8000-000000000004', 'tone', '{ai}', 'continuous', 0, 100, 'higher_better'),
  (5, 'd5000000-0000-4000-8000-000000000005', 'facts', '{ai}', 'continuous', 0, 100, 'higher_better');
INSERT INTO p_1.eval_suites (id, uuid, name, dimension_overrides, excluded_case_ids) VALUES
  (1, '50000000-0000-4000-8000-000000000001', 'suite', '{"4": {"weight": 2}, "77": {"weight": 1}}', '["2", "78"]');

INSERT INTO p_1.eval_runs (id, uuid, dataset_id, application_id, application_version_id, created_at, snapshot) VALUES
  (1, 'f0000000-0000-4000-8000-000000000001', 1, 1, 1, '2026-01-01', '{"cases": [{"id": "1", "order_index": 0}, {"id": "3", "order_index": 1}],
    "dimensions": {"4": {"name": "tone"}, "9": {"name": "old"}}, "bindings": [{"dimension_id": "4", "weight": 1}, {"dimension_id": "9", "weight": 1}],
    "suite_id": "1", "suite_overrides": {"dimensions": ["4"], "excluded_cases": ["2"]}}'),
  (2, 'c0000000-0000-4000-8000-000000000002', 1, 1, 1, '2026-01-01', '{}'),
  (3, 'a0000000-0000-4000-8000-000000000003', 1, 1, 1, '2026-01-01', '{}');
INSERT INTO p_2.eval_runs (id, uuid, dataset_id, created_at) VALUES (1, 'e0000000-0000-4000-8000-000000000001', 1, '2026-01-01');
INSERT INTO p_1.eval_results (run_id, dataset_case_id, dimension_id, status, native_score, normalized_score) VALUES
  (1, 1, 4, 'ok', 1, 10), (1, 1, 9, 'ok', 2, 20), (1, 3, 4, 'ok', 3, 30), (1, 3, 9, 'ok', 4, 40);
INSERT INTO p_1.eval_human_scores (run_id, dataset_case_id, dimension_id, native_score, normalized_score, note, created_at) VALUES
  (1, 3, 9, 1, 10, 'older', '2026-01-01'), (1, 3, 9, 2, 20, 'newer', '2026-01-01');
INSERT INTO p_1.eval_case_runs (run_id, dataset_case_id, execution_id) VALUES (1, 1, 'exec-1');

INSERT INTO p_1.monitoring_runs (id, uuid, application_id, application_version_id, mode, live_eval_run_id, created_at) VALUES
  (1, 'f1000000-0000-4000-8000-000000000001', 1, 1, 'live', 2, '2026-01-01'), (2, 'a1000000-0000-4000-8000-000000000002', 1, 1, 'history', NULL, '2026-01-01');
INSERT INTO p_1.monitoring_turn_results (run_id, conversation_id, conversation_uuid, question_group_uuid, response_group_uuid, text_digest, answering_version_id, label, status, score, dimension_scores)
  SELECT 2, id, uuid, gen_random_uuid(), gen_random_uuid(), sha256('x'), 1, 'Turn 1', 'ok', 50, '{"4": 50}' FROM p_1.chat_conversations ORDER BY id LIMIT 1;

INSERT INTO elitea_lifecycle.release_gate_suites (tenant_project_id, application_id, dataset_id, regression, criteria) VALUES
  (1, 1, 1, true, '[{"dimension_id": "4", "kind": "threshold", "min_score": 50}]');
INSERT INTO elitea_lifecycle.release_gates (tenant_project_id, application_id, kind, candidate_version_id, state, runs_started_at, evaluated_at, suites, outcome, failures) VALUES
  (1, 1, 'change', 1, 'failed', now(), now(),
   '[{"application_id": 1, "dataset_id": 1, "criteria": [{"dimension_id": "4", "kind": "threshold"}]}]',
   '[{"dataset_id": 1, "criteria": [{"dimension_id": "4", "status": "failed"}], "regressed_cases": [{"case_id": "3", "name": "", "dimension_ids": ["9"]}]}]',
   '[{"code": "x", "dataset_id": 1, "eval_run_id": 3, "dimension_id": "4", "cases": [{"case_id": "1", "dimension_ids": ["4"]}]}, {"code": "y", "dataset_id": 88}]');
INSERT INTO elitea_lifecycle.release_gate_runs (gate_id, dataset_id, role, application_version_id, eval_run_id)
  SELECT id, 1, 'candidate', 1, 3 FROM elitea_lifecycle.release_gates;
INSERT INTO elitea_lifecycle.scheduled_evaluations (tenant_project_id, application_id, attempt, attempt_reason, attempt_started_at, run_ids, scored_version_id, scored_digest, suite_scores) VALUES
  (1, 1, 1, 'r', now(), '{1,3}', 1, sha256('v'), '{"1": "2026-01-01T00:00:00Z"}'),
  (1, 2, 1, 'r', now(), '{}', 9999, sha256('v'), '{"1": "2026-01-01T00:00:00Z"}');

INSERT INTO gateway.llm_request_logs (project_id, route, execution_id) VALUES
  (1, 'a', 'eval:1:case:1'), (1, 'b', 'eval:1:judge:3'), (2, 'c', 'eval:1:case:1'), (1, 'd', 'eval:99:case:1'), (1, 'e', 'exec-1'), (NULL, 'f', 'eval:1:case:1');
INSERT INTO gateway.llm_usage_events (event_id, project_id, period_start, period_end, execution_id) VALUES (gen_random_uuid(), 1, now(), now(), 'eval:3:judge:2');
`

func TestEvaluationAndMonitoringAreGUIDsAfterTheUpgrade(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, `TRUNCATE elitea_lifecycle.release_gates CASCADE`)
	exec(t, pool, evaluationRows)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	const (
		run1, run2, run3     = "f0000000-0000-4000-8000-000000000001", "c0000000-0000-4000-8000-000000000002", "a0000000-0000-4000-8000-000000000003"
		dataset1             = "d1000000-0000-4000-8000-000000000001"
		case1, case2         = "ca000000-0000-4000-8000-000000000001", "c0000000-0000-4000-8000-000000000002"
		dimension4           = "d4000000-0000-4000-8000-000000000004"
		run1Other, caseOther = "e0000000-0000-4000-8000-000000000001", "ce000000-0000-4000-8000-000000000001"
	)
	project1 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`)
	require.Equal(t, run3, guid(`SELECT uuid::text FROM p_1.eval_runs ORDER BY id DESC LIMIT 1`))
	resultOrder := column(t, pool, `SELECT uuid::text FROM p_1.eval_results ORDER BY id`)

	runTheSwitch(t, pool, guidswitch.RuntimeSteps(guidswitch.RuntimeOptions{}), guidswitch.RuntimeAfterSteps())

	p1, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	q := func(sql string) string { return strings.ReplaceAll(sql, "$S", pgx.Identifier{p1}.Sanitize()) }

	// The latest run is the same one before and after, and a new one is the latest.
	require.Equal(t, run3, guid(q(`SELECT id::text FROM $S.eval_runs ORDER BY seq DESC LIMIT 1`)))
	require.NotEqual(t, run3, guid(q(`SELECT id::text FROM $S.eval_runs ORDER BY id DESC LIMIT 1`)), "an order by GUID gives another one, which is why nothing reads it")
	require.Equal(t, "a1000000-0000-4000-8000-000000000002", guid(q(`SELECT id::text FROM $S.monitoring_runs WHERE application_id IS NOT NULL ORDER BY seq DESC LIMIT 1`)))
	require.Equal(t, "newer", guid(q(`SELECT note FROM $S.eval_human_scores ORDER BY seq DESC LIMIT 1`)), "the newest human score is the one in force")
	require.Equal(t, resultOrder, column(t, pool, q(`SELECT id::text FROM $S.eval_results ORDER BY seq`)))
	exec(t, pool, q(`INSERT INTO $S.eval_runs (dataset_id, trigger_type) VALUES ('`+dataset1+`', 'offline_batch')`))
	require.Equal(t, "offline_batch", guid(q(`SELECT trigger_type FROM $S.eval_runs ORDER BY seq DESC LIMIT 1`)))

	// A case and a dimension that are gone keep one GUID in every place that names
	// them, so the scores of a run still meet its snapshot.
	goneCase := guid(q(`SELECT DISTINCT dataset_case_id::text FROM $S.eval_human_scores`))
	goneDimension := guid(q(`SELECT DISTINCT dimension_id::text FROM $S.eval_human_scores`))
	require.NotEqual(t, guidswitch.NilGUID, goneCase)
	require.NotEqual(t, guidswitch.NilGUID, goneDimension)
	require.Equal(t, []string{case1 + dimension4, case1 + goneDimension, goneCase + dimension4, goneCase + goneDimension},
		column(t, pool, q(`SELECT dataset_case_id::text || dimension_id::text FROM $S.eval_results WHERE run_id = '`+run1+`' ORDER BY seq`)))
	require.JSONEq(t, fmt.Sprintf(`{"cases": [{"id": %[1]q, "order_index": 0}, {"id": %[2]q, "order_index": 1}],
 "dimensions": {%[3]q: {"name": "tone"}, %[4]q: {"name": "old"}}, "bindings": [{"dimension_id": %[3]q, "weight": 1}, {"dimension_id": %[4]q, "weight": 1}],
 "suite_id": "50000000-0000-4000-8000-000000000001", "suite_overrides": {"dimensions": [%[3]q], "excluded_cases": [%[5]q]}}`,
		case1, goneCase, dimension4, goneDimension, case2), guid(q(`SELECT snapshot::text FROM $S.eval_runs WHERE id = '`+run1+`'`)))
	require.JSONEq(t, fmt.Sprintf(`{%q: {"weight": 2}}`, dimension4), guid(q(`SELECT dimension_overrides::text FROM $S.eval_suites`)), "a suite forgets a dimension that is gone")
	require.JSONEq(t, fmt.Sprintf(`[%q]`, case2), guid(q(`SELECT excluded_case_ids::text FROM $S.eval_suites`)))

	require.Equal(t, run2, guid(q(`SELECT live_eval_run_id::text FROM $S.monitoring_runs WHERE live_eval_run_id IS NOT NULL`)))
	require.JSONEq(t, fmt.Sprintf(`{%q: 50}`, dimension4), guid(q(`SELECT dimension_scores::text FROM $S.monitoring_turn_results`)))

	// The gates, their guard included.
	require.Equal(t, dataset1+"/"+run3, guid(`SELECT dataset_id::text || '/' || eval_run_id::text FROM elitea_lifecycle.release_gate_runs`))
	require.JSONEq(t, fmt.Sprintf(`[{"dimension_id": %q, "kind": "threshold", "min_score": 50}]`, dimension4), guid(`SELECT criteria::text FROM elitea_lifecycle.release_gate_suites WHERE dataset_id = '`+dataset1+`'`))
	require.Equal(t, dataset1+"/"+dimension4, guid(`SELECT (suites -> 0 ->> 'dataset_id') || '/' || (suites #>> '{0,criteria,0,dimension_id}') FROM elitea_lifecycle.release_gates`))
	require.JSONEq(t, fmt.Sprintf(`[{"dataset_id": %q, "criteria": [{"dimension_id": %q, "status": "failed"}], "regressed_cases": [{"case_id": %q, "name": "", "dimension_ids": [%q]}]}]`,
		dataset1, dimension4, goneCase, goneDimension), guid(`SELECT outcome::text FROM elitea_lifecycle.release_gates`))
	require.JSONEq(t, fmt.Sprintf(`{"code": "x", "dataset_id": %q, "eval_run_id": %q, "dimension_id": %q, "cases": [{"case_id": %q, "dimension_ids": [%q]}]}`,
		dataset1, run3, dimension4, case1, dimension4), guid(`SELECT (failures -> 0)::text FROM elitea_lifecycle.release_gates`))
	_, err = pool.Exec(ctx, `UPDATE elitea_lifecycle.release_gates SET outcome = '[]'`)
	require.ErrorContains(t, err, "immutable", "the guard of the gates works again")
	_, err = pool.Exec(ctx, q(`UPDATE $S.eval_human_scores SET note = 'x'`))
	require.ErrorContains(t, err, "append-only", "the guard of the scores works again")

	// The schedule: a mark of a version that is gone is cleared as a whole.
	require.Equal(t, run1+","+run3, guid(`SELECT array_to_string(run_ids, ',') FROM elitea_lifecycle.scheduled_evaluations WHERE scored_version_id IS NOT NULL`))
	require.JSONEq(t, fmt.Sprintf(`{%q: "2026-01-01T00:00:00Z"}`, dataset1), guid(`SELECT suite_scores::text FROM elitea_lifecycle.scheduled_evaluations WHERE scored_version_id IS NOT NULL`))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_lifecycle.scheduled_evaluations WHERE scored_version_id IS NULL AND scored_digest IS NULL AND suite_scores = '{}'`))

	// The calls of a run. The run 1 of two projects is two runs.
	call := func(route string) string {
		return guid(`SELECT execution_id FROM gateway.llm_request_logs WHERE route = $1`, route)
	}
	require.Equal(t, "eval:"+run1+":case:"+case1, call("a"))
	require.Equal(t, "eval:"+run1+":judge:"+goneCase, call("b"))
	require.Equal(t, "eval:"+run1Other+":case:"+caseOther, call("c"))
	require.Equal(t, "eval:99:case:1", call("d"), "a run that is gone")
	require.Equal(t, "exec-1", call("e"))
	require.Equal(t, "eval:1:case:1", call("f"), "a call without a project")
	require.Equal(t, "eval:"+run3+":judge:"+case2, guid(`SELECT execution_id FROM gateway.llm_usage_events`))

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.True(t, report.Finished)
	require.Empty(t, report.Problems)
}
