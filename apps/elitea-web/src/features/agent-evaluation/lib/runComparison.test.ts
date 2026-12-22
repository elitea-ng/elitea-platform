import { describe, expect, it } from 'vitest';

import type { AnalyticsEvaluationRun, EvalRun, EvalRunResult } from '@/shared/api/generated/model';

import { compareRuns, type MetricKey, type RunComparison } from './runComparison';
import { dimensionAverages } from './runInsights';

function result(caseId: string, dimensionId: string, normalized: number | null, evidence: Record<string, unknown> = {}): EvalRunResult {
  return {
    id: `${caseId}-${dimensionId}`,
    run_id: '1',
    dataset_case_id: caseId,
    dimension_id: dimensionId,
    status: normalized === null ? 'error' : 'ok',
    native_score: normalized,
    normalized_score: normalized,
    evidence,
  };
}

function run(id: string, overrides: Partial<EvalRun> = {}): EvalRun {
  return {
    id,
    dataset_id: '5',
    status: 'finished',
    execution_mode: 'predict_blocking',
    progress: { done: 1, total: 1 },
    headline_score: 50,
    created_at: `2026-11-0${id}T00:00:00Z`,
    ...overrides,
  };
}

const figures = (tokens: number, cost: number | undefined, unpriced = 0) => ({
  llm_calls: 1,
  prompt_tokens: tokens,
  completion_tokens: 0,
  total_tokens: tokens,
  errors: 0,
  avg_duration_ms: 1,
  unpriced_calls: unpriced,
  ...(cost === undefined ? {} : { total_cost: cost }),
});

function analytics(byCase: Record<string, { tokens: number; cost?: number; unpriced?: number }>, extra: Partial<AnalyticsEvaluationRun> = {}): AnalyticsEvaluationRun {
  return {
    run_id: '1',
    application_id: 1,
    application_version_id: 1,
    status: 'finished',
    created_by: 1,
    created_at: '2026-11-01T00:00:00Z',
    available: true,
    by_case: Object.entries(byCase).map(([caseId, entry]) => ({
      case_id: caseId,
      agent: figures(entry.tokens, entry.cost, entry.unpriced),
      judge: figures(0, undefined),
    })),
    ...extra,
  };
}

/** Results for cases `ids`, each with its latency (ms) and optionally a timeout. */
function results(latencies: Record<string, number>, timedOut: readonly string[] = []): EvalRunResult[] {
  return Object.entries(latencies).map(([id, latency]) =>
    result(id, '1', 80, { agent_latency_ms: latency, ...(timedOut.includes(id) ? { agent_timed_out: true } : {}) }),
  );
}

function rowOf(comparison: RunComparison, key: MetricKey) {
  const row = comparison.rows.find((entry) => entry.key === key);
  if (row === undefined) throw new Error(`no ${key} row`);
  return row;
}

const SIX = ['1', '2', '3', '4', '5', '6'];
const flat = (value: number, ids: readonly string[] = SIX): Record<string, number> => Object.fromEntries(ids.map((id) => [id, value]));

describe('compareRuns: scores', () => {
  it('compares only the dimensions both runs scored', () => {
    const now = [result('a', '1', 80), result('b', '1', 60), result('a', '2', 90)];
    const before = [result('a', '1', 50), result('b', '1', 50), result('a', '3', 10)];
    expect(dimensionAverages(now).get('1')).toBe(70);
    const comparison = compareRuns(
      { run: run('2', { headline_score: 75 }), results: now, analytics: undefined },
      { run: run('1', { headline_score: 50 }), results: before, analytics: undefined },
    );
    expect(comparison.headline).toBe(25);
    expect(comparison.dimensions).toEqual([{ dimensionId: '1', current: 70, previous: 50, delta: 20 }]);
  });

  it('gives no headline delta between runs made by different headline rules', () => {
    const weighted: Partial<EvalRun> = { snapshot: { headline_rule: 'weighted_per_case' } };
    const mixed = compareRuns(
      { run: run('2', { headline_score: 75, ...weighted }), results: [], analytics: undefined },
      { run: run('1', { headline_score: 50 }), results: [], analytics: undefined },
    );
    expect(mixed.headline).toBeUndefined();
    const same = compareRuns(
      { run: run('2', { headline_score: 75, ...weighted }), results: [], analytics: undefined },
      { run: run('1', { headline_score: 50, ...weighted }), results: [], analytics: undefined },
    );
    expect(same.headline).toBe(25);
  });
});

describe('compareRuns: latency verdicts over the matched cases', () => {
  it('judges the p50 and p95 and flags the run Slower than reference', () => {
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(22_000)), analytics: undefined },
      { run: run('1'), results: results(flat(14_000)), analytics: undefined },
    );
    expect(comparison.matchedCases).toBe(6);
    expect(comparison.totalCases).toBe(6);
    expect(rowOf(comparison, 'p50').change.verdict).toBe('worse');
    expect(rowOf(comparison, 'p95').change.verdict).toBe('worse');
    expect(comparison.slower).toBe(true);
  });

  it('is not Slower when the change is noise or better', () => {
    const noise = compareRuns(
      { run: run('2'), results: results(flat(15_000)), analytics: undefined },
      { run: run('1'), results: results(flat(14_000)), analytics: undefined },
    );
    expect(rowOf(noise, 'p50').change.verdict).toBe('within_noise');
    expect(noise.slower).toBe(false);
    const faster = compareRuns(
      { run: run('2'), results: results(flat(5_000)), analytics: undefined },
      { run: run('1'), results: results(flat(14_000)), analytics: undefined },
    );
    expect(rowOf(faster, 'p50').change.verdict).toBe('better');
    expect(faster.slower).toBe(false);
  });

  it('judges only the cases both runs ran', () => {
    // The reference also ran cases 7 and 8, very slowly: they must not move its p50.
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(10_000)), analytics: undefined },
      { run: run('1'), results: results({ ...flat(10_000), '7': 90_000, '8': 90_000, '9': 90_000, '10': 90_000, '11': 90_000 }), analytics: undefined },
    );
    expect(rowOf(comparison, 'p50').change.verdict).toBe('unchanged');
    expect(comparison.matchedCases).toBe(6);
    expect(comparison.onlyInOne).toBe(5);
  });

  it('leaves a newly timed out case out of latency and names it', () => {
    const ten = ['1', '2', '3', '4', '5', '6', '7', '8', '9', '10'];
    const comparison = compareRuns(
      { run: run('2'), results: results({ ...flat(10_000, ten), '10': 600_000 }, ['10']), analytics: undefined },
      { run: run('1'), results: results(flat(10_000, ten)), analytics: undefined },
    );
    expect(comparison.newlyTimedOut).toEqual(['10']);
    expect(rowOf(comparison, 'p95')).toMatchObject({ judged: 9, leftOut: 1 });
    expect(rowOf(comparison, 'p95').change.verdict).toBe('unchanged');
    // The run is flagged even though no latency row is Worse.
    expect(comparison.slower).toBe(true);
  });

  it('does not call a case that timed out in both runs newly timed out', () => {
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(10_000), ['1']), analytics: undefined },
      { run: run('1'), results: results(flat(10_000), ['1']), analytics: undefined },
    );
    expect(comparison.newlyTimedOut).toEqual([]);
    expect(comparison.slower).toBe(false);
  });

  it('says Not comparable, with no verdict, when too few cases match', () => {
    const ten = ['1', '2', '3', '4', '5', '6', '7', '8', '9', '10'];
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(30_000, ten)), analytics: undefined },
      { run: run('1'), results: results(flat(1_000, ['1', '2', '3', '20', '21', '22'])), analytics: undefined },
    );
    expect(comparison.matchedCases).toBe(3);
    expect(comparison.tooFewMatched).toBe(true);
    for (const row of comparison.rows) {
      expect(row.change.verdict).toBe('not_comparable');
      expect(row.reason).toBe('too_few_cases');
    }
    expect(comparison.slower).toBe(false);
  });

  it('is Not comparable when a side recorded no latency', () => {
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(5_000)), analytics: undefined },
      { run: run('1'), results: SIX.map((id) => result(id, '1', 80)), analytics: undefined },
    );
    expect(rowOf(comparison, 'p50')).toMatchObject({ reason: 'no_values' });
    expect(rowOf(comparison, 'p50').change.verdict).toBe('not_comparable');
  });
});

describe('compareRuns: agent tokens and cost', () => {
  const perCase = (tokens: number, cost?: number, unpriced = 0) =>
    Object.fromEntries(SIX.map((id) => [id, { tokens, ...(cost === undefined ? {} : { cost }), unpriced }]));

  it('sums the matched cases and judges the change', () => {
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(1)), analytics: analytics(perCase(2_000, 0.02)) },
      { run: run('1'), results: results(flat(1)), analytics: analytics(perCase(1_000, 0.01)) },
    );
    expect(rowOf(comparison, 'tokens').change).toMatchObject({ current: 12_000, previous: 6_000, verdict: 'worse' });
    expect(rowOf(comparison, 'cost').change.verdict).toBe('worse');
  });

  it('makes cost Not comparable, not a verdict, when a call has no price', () => {
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(1)), analytics: analytics(perCase(2_000, 0.02, 1)) },
      { run: run('1'), results: results(flat(1)), analytics: analytics(perCase(1_000, 0.01)) },
    );
    expect(rowOf(comparison, 'cost')).toMatchObject({ reason: 'unknown_cost' });
    expect(rowOf(comparison, 'cost').change.verdict).toBe('not_comparable');
    // Tokens are exact and still judged.
    expect(rowOf(comparison, 'tokens').change.verdict).toBe('worse');
  });

  it('is Not comparable without analytics or when the per-case list was cut', () => {
    const missing = compareRuns(
      { run: run('2'), results: results(flat(1)), analytics: undefined },
      { run: run('1'), results: results(flat(1)), analytics: analytics(perCase(1_000, 0.01)) },
    );
    expect(rowOf(missing, 'tokens')).toMatchObject({ reason: 'not_recorded' });
    const cut = compareRuns(
      { run: run('2'), results: results(flat(1)), analytics: analytics(perCase(1_000, 0.01), { by_case_truncated: true }) },
      { run: run('1'), results: results(flat(1)), analytics: analytics(perCase(1_000, 0.01)) },
    );
    expect(rowOf(cut, 'cost').change.verdict).toBe('not_comparable');
  });
});

describe('compareRuns: tool calls', () => {
  const trajectory = (calls: number) => ({ trajectory: { steps: 1, tool_calls: calls }, agent_latency_ms: 1 });
  const agentRun = (id: string) => run(id, { execution_mode: 'runtime_plane' });

  it('has a Tool calls row for agent runs only, summed over the matched cases', () => {
    const now = SIX.map((id) => result(id, '1', 80, trajectory(4)));
    const before = SIX.map((id) => result(id, '1', 80, trajectory(3)));
    const comparison = compareRuns(
      { run: agentRun('2'), results: now, analytics: undefined },
      { run: agentRun('1'), results: before, analytics: undefined },
    );
    expect(rowOf(comparison, 'toolCalls').change).toMatchObject({ current: 24, previous: 18, verdict: 'worse' });
    const single = compareRuns(
      { run: run('2'), results: now, analytics: undefined },
      { run: run('1'), results: before, analytics: undefined },
    );
    expect(single.rows.some((row) => row.key === 'toolCalls')).toBe(false);
  });
});

describe('compareRuns: review fixes', () => {
  it('compares dimension averages over the matched cases only and the headline only for the same cases', () => {
    // The reference also ran a hard case "h" (score 0) that this run excluded.
    const now = [result('a', '1', 80), result('b', '1', 80)];
    const before = [result('a', '1', 80), result('b', '1', 80), result('h', '1', 0)];
    const comparison = compareRuns(
      { run: run('2', { headline_score: 80 }), results: now, analytics: undefined },
      { run: run('1', { headline_score: 53 }), results: before, analytics: undefined },
    );
    expect(comparison.dimensions).toEqual([{ dimensionId: '1', current: 80, previous: 80, delta: 0 }]);
    expect(comparison.sameCases).toBe(false);
    expect(comparison.headline).toBeUndefined();
  });

  it('does not flag Slower when the run is not judged at all', () => {
    const ten = ['1', '2', '3', '4', '5', '6', '7', '8', '9', '10'];
    const comparison = compareRuns(
      { run: run('2'), results: results({ ...flat(1_000, ten), '1': 600_000 }, ['1']), analytics: undefined },
      { run: run('1'), results: results(flat(1_000, ['1', '2', '20', '21'])), analytics: undefined },
    );
    expect(comparison.tooFewMatched).toBe(true);
    expect(comparison.newlyTimedOut).toEqual(['1']);
    expect(comparison.slower).toBe(false);
  });

  it('leaves a case that timed out in the reference out of latency too', () => {
    const comparison = compareRuns(
      { run: run('2'), results: results(flat(4_000)), analytics: undefined },
      { run: run('1'), results: results({ ...flat(4_000), '1': 120_000 }, ['1']), analytics: undefined },
    );
    expect(rowOf(comparison, 'p95')).toMatchObject({ judged: 5, leftOut: 1 });
    expect(rowOf(comparison, 'p95').change.verdict).toBe('unchanged');
  });
});
