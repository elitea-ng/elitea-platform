import { describe, expect, it } from 'vitest';

import type { AnalyticsEvaluationRun, EvalRun } from '@/shared/api/generated/model';

import { limitRows } from './runLimits';

function run(limits: Record<string, unknown>, extra: Partial<EvalRun> = {}): EvalRun {
  return {
    id: '00000001-0000-4000-8001-000000000000',
    dataset_id: '5',
    status: 'finished',
    execution_mode: 'predict_blocking',
    progress: { done: 5, total: 5 },
    headline_score: 90,
    snapshot: { limits },
    ...extra,
  };
}

const agent = (tokens: number, cost: number | undefined, unpriced = 0) => ({
  llm_calls: 1,
  prompt_tokens: tokens,
  completion_tokens: 0,
  total_tokens: tokens,
  errors: 0,
  avg_duration_ms: 1,
  unpriced_calls: unpriced,
  ...(cost === undefined ? {} : { total_cost: cost }),
});

function analytics(cases: ReadonlyArray<[number, number | undefined, number?]>, extra: Partial<AnalyticsEvaluationRun> = {}): AnalyticsEvaluationRun {
  const total = cases.reduce((sum, [tokens]) => sum + tokens, 0);
  const cost = cases.reduce((sum, [, c]) => sum + (c ?? 0), 0);
  const unpriced = cases.reduce((sum, [, , u]) => sum + (u ?? 0), 0);
  return {
    run_id: '00000001-0000-4000-8001-000000000000',
    application_id: '00000001-0000-4000-8001-000000000000',
    application_version_id: '00000001-0000-4000-8001-000000000000',
    status: 'finished',
    created_by: '00000001-0000-4000-8001-000000000000',
    created_at: '2026-11-01T00:00:00Z',
    available: true,
    agent: agent(total, cost, unpriced),
    by_case: cases.map(([tokens, c, u], index) => ({ case_id: String(index + 1), agent: agent(tokens, c, u ?? 0), judge: agent(0, undefined) })),
    ...extra,
  };
}

const byKey = (rows: ReturnType<typeof limitRows>, key: string) => rows.find((row) => row.key === key);

describe('limitRows: each limit is judged on its own', () => {
  // The v1 scenario of issue 4157: four limits, all over; none hides another.
  it('reports every limit over, with K of N cases for the per-case ones', () => {
    const limits = { token_limit_per_case: 130, cost_limit_per_case: 0.0008, token_limit_per_run: 300, cost_limit_per_run: 0.002, on_run_limit: 'report' };
    const rows = limitRows(
      run(limits, { limit_reached: 'tokens' }),
      analytics([[200, 0.001], [150, 0.0009], [140, 0.0008], [100, 0.0005], [108, 0.0004]]),
      5,
    );
    expect(rows.map((row) => row.key)).toEqual(['tokensPerCase', 'costPerCase', 'tokensPerRun', 'costPerRun']);
    expect(rows.map((row) => row.verdict)).toEqual(['over', 'over', 'over', 'over']);
    expect(byKey(rows, 'tokensPerCase')).toMatchObject({ casesOver: 3, cases: 5, used: 200 });
    expect(byKey(rows, 'costPerCase')).toMatchObject({ casesOver: 3, cases: 5 });
    expect(byKey(rows, 'tokensPerRun')).toMatchObject({ used: 698, reportedOnly: true });
  });

  it('keeps a limit Within when only another one is over', () => {
    const rows = limitRows(
      run({ token_limit_per_case: 1000, token_limit_per_run: 100 }, { limit_reached: 'tokens' }),
      analytics([[50, 0.1], [60, 0.1]]),
      2,
    );
    expect(byKey(rows, 'tokensPerCase')?.verdict).toBe('within');
    expect(byKey(rows, 'tokensPerRun')?.verdict).toBe('over');
  });

  it('is Over from the run row alone when the analytics are gone', () => {
    const rows = limitRows(run({ token_limit_per_run: 100 }, { limit_reached: 'tokens' }), undefined, 3);
    expect(byKey(rows, 'tokensPerRun')?.verdict).toBe('over');
  });
});

describe('limitRows: Unknown is never Within', () => {
  it('reads Unknown when the figures cannot be read', () => {
    const unavailable = analytics([], { available: false, unavailable_reason: 'log_pruned' });
    const rows = limitRows(run({ token_limit_per_case: 10, token_limit_per_run: 10, cost_limit_per_run: 1 }), unavailable, 4);
    expect(rows.map((row) => row.verdict)).toEqual(['unknown', 'unknown', 'unknown']);
    expect(limitRows(run({ token_limit_per_case: 10 }), undefined, 4)[0]?.verdict).toBe('unknown');
  });

  it('reads Unknown when the per-case list was cut', () => {
    const rows = limitRows(run({ token_limit_per_case: 1000 }), analytics([[5, 0.1]], { by_case_truncated: true }), 1);
    expect(rows[0]?.verdict).toBe('unknown');
  });

  it('reads a cost with an unpriced call Unknown unless the limit is already reached', () => {
    const under = limitRows(run({ cost_limit_per_run: 5, cost_limit_per_case: 5 }), analytics([[100, 0.01, 1]]), 1);
    expect(under.map((row) => row.verdict)).toEqual(['unknown', 'unknown']);
    const reached = limitRows(run({ cost_limit_per_run: 0.005 }), analytics([[100, 0.01, 1]]), 1);
    expect(reached[0]?.verdict).toBe('over');
  });

  it('reads Unknown for a cost limit the run says it could not check', () => {
    const rows = limitRows(run({ cost_limit_per_run: 5 }, { limit_unchecked: 'cost' }), analytics([[100, 0.01]]), 1);
    expect(rows[0]?.verdict).toBe('unknown');
  });

  it('is Within only when the figures were read and are under', () => {
    const rows = limitRows(run({ token_limit_per_case: 1000, cost_limit_per_run: 5 }), analytics([[100, 0.01], [200, 0.02]]), 2);
    expect(rows.map((row) => row.verdict)).toEqual(['within', 'within']);
  });
});

describe('limitRows', () => {
  it('has no rows for a run without limits', () => {
    expect(limitRows(run({}), analytics([[1, 1]]), 1)).toEqual([]);
    expect(limitRows({ ...run({}), snapshot: undefined }, undefined, 0)).toEqual([]);
  });
});

describe('limitRows: cost limits are judged on the billed cost (issue 4142)', () => {
  const calls = { expected_calls: 2, billed_calls: 1 };
  const limits = { token_limit_per_run: 1, cost_limit_per_case: 0.005, cost_limit_per_run: 0.005 };
  // The estimate of the run is 0.02, over both limits.
  const withState = (state: string, nano?: number): AnalyticsEvaluationRun => {
    const settlement = { state, ...calls, ...(nano === undefined ? {} : { billed_nano_usd: nano }) };
    const base = analytics([[100, 0.02]]);
    return { ...base, agent_settlement: settlement, by_case: base.by_case?.map((entry) => ({ ...entry, agent_settlement: settlement })) };
  };

  it('reads Unknown while settling, even for the limit the run stopped at, and leaves token limits alone', () => {
    const rows = limitRows(run(limits, { limit_reached: 'cost' }), withState('evaluation.cost_settling'), 1);
    expect(byKey(rows, 'tokensPerRun')).toMatchObject({ verdict: 'over', settling: false });
    expect(byKey(rows, 'costPerCase')).toMatchObject({ verdict: 'unknown', settling: true, used: undefined });
    expect(byKey(rows, 'costPerRun')).toMatchObject({ verdict: 'unknown', settling: true, used: undefined });
  });

  it('uses the billed amount once settled, whatever the estimate says', () => {
    const under = limitRows(run(limits), withState('evaluation.cost_settled', 4_000_000), 1);
    expect(byKey(under, 'costPerCase')).toMatchObject({ verdict: 'within', used: 0.004 });
    expect(byKey(under, 'costPerRun')).toMatchObject({ verdict: 'within', used: 0.004 });
    const over = limitRows(run(limits), withState('evaluation.cost_settled', 5_000_000), 1);
    expect(byKey(over, 'costPerCase')?.verdict).toBe('over');
    expect(byKey(over, 'costPerRun')?.verdict).toBe('over');
  });

  it('is never Within when the billed cost cannot be determined', () => {
    const rows = limitRows(run(limits), withState('evaluation.cost_unknown'), 1);
    expect(byKey(rows, 'costPerCase')).toMatchObject({ verdict: 'unknown', casesUnknown: 1 });
    expect(byKey(rows, 'costPerRun')?.verdict).toBe('unknown');
    expect(byKey(limitRows(run(limits, { limit_reached: 'cost' }), withState('evaluation.cost_unknown'), 1), 'costPerRun')?.verdict).toBe('over');
  });
});
