/** A finished run with two users and two models, whose rows add up to its totals. */
import type { AnalyticsEvaluationRun, AnalyticsUsageFigures, EvalRun, EvalScorecard } from '@/shared/api/generated/model';

const settled = (nano: number, calls: number) => ({
  state: 'evaluation.cost_settled',
  billed_nano_usd: nano,
  billed_calls: calls,
  expected_calls: calls,
});

function figures(calls: number, prompt: number, completion: number, cost: number): AnalyticsUsageFigures {
  return {
    llm_calls: calls,
    prompt_tokens: prompt,
    completion_tokens: completion,
    cache_read_tokens: 10,
    cache_write_tokens: 5,
    total_tokens: prompt + completion,
    errors: 0,
    avg_duration_ms: 1200,
    input_cost: cost / 2,
    output_cost: cost / 2,
    total_cost: cost,
    unpriced_calls: 0,
  };
}

export const RUN: EvalRun = {
  id: '9',
  dataset_id: '5',
  application_version_id: '00000001-0000-4000-8001-000000000000',
  status: 'finished',
  execution_mode: 'runtime_plane',
  progress: { done: 3, total: 3 },
  headline_score: 50,
  started_at: '2026-12-20T10:00:00Z',
  snapshot: {
    suite_id: '4',
    dimensions: { '3': { name: 'Helpfulness' } },
    bindings: [{ dimension_id: '3', target: 70, target_operator: '>=' }],
  },
  summary: {
    verdict: 'evaluation.verdict_warning',
    reasons: ['evaluation.verdict_reason_targets_missed'],
    cases: 3,
    met_all_targets: 0,
    missed: 3,
    errors: 0,
    unscored: 0,
    no_targets: 0,
    targets: 1,
    targets_missed: 1,
  },
};

export const ANALYTICS = {
  run_id: '9',
  available: true,
  totals: figures(5, 500, 50, 0.05),
  settlement: settled(60_000_000, 5),
  by_user: [
    { ...figures(3, 300, 30, 0.03), user_id: '7', email: 'ada@example.com', name: 'Ada', settlement: settled(40_000_000, 3) },
    { ...figures(2, 200, 20, 0.02), user_id: '', settlement: settled(20_000_000, 2) },
  ],
  by_model: [
    { ...figures(3, 300, 30, 0.03), provider: 'p', model: 'agent-model', settlement: settled(40_000_000, 3) },
    { ...figures(2, 200, 20, 0.02), provider: 'p', model: 'judge-model', settlement: settled(20_000_000, 2) },
  ],
  step_coverage: { case_runs: 3, recorded_runs: 2 },
  tools: [{ tool_name: 'search', toolkit_id: '00000007-0000-4000-8001-000000000000', toolkit_name: 'Docs', calls: 4, users: 1, errors: 1, avg_duration_ms: 250 }],
  health: [{ event_type: 'tool_call', total: 4, errors: 1, error_rate: 25, avg_duration_ms: 250 }],
} as unknown as AnalyticsEvaluationRun;

export function scorecardOf(run: EvalRun = RUN, input = 'What is new?'): EvalScorecard {
  return {
    run,
    results: [
      {
        id: '1',
        run_id: run.id,
        dataset_case_id: '11',
        dimension_id: '3',
        status: 'ok',
        native_score: 3,
        normalized_score: 50,
        target_met: false,
        verdict: { reason: '=cmd|calc' },
        evidence: { input, trajectory: [{ output: 'a step output' }] },
      },
      { id: '2', run_id: run.id, dataset_case_id: '12', dimension_id: '3', status: 'error', verdict: { error: 'timed out' }, evidence: {} },
    ],
    headline_score: 50,
    total: 2,
    offset: 0,
    unavailable: [],
  } as unknown as EvalScorecard;
}
