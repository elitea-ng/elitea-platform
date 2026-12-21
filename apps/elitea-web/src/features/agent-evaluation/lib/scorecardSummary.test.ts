import { describe, expect, it } from 'vitest';

import type { EvalRun, EvalRunResult } from '@/shared/api/generated/model';

import { endedAtLimit, headlineRuleOf, summarizeDimensions, targetVerdict } from './scorecardSummary';

function result(overrides: Partial<EvalRunResult>): EvalRunResult {
  return {
    id: 'r',
    run_id: '1',
    dataset_case_id: '10',
    dimension_id: '3',
    status: 'ok',
    native_score: 100,
    normalized_score: 100,
    target_met: true,
    ...overrides,
  };
}

function run(snapshot: Record<string, unknown>): EvalRun {
  return {
    id: '1',
    dataset_id: '5',
    status: 'finished',
    execution_mode: 'predict_blocking',
    progress: { done: 3, total: 3 },
    headline_score: 66.67,
    snapshot,
  } as unknown as EvalRun;
}

describe('the scorecard summary', () => {
  it('names the headline rule the run was started under', () => {
    expect(headlineRuleOf(run({ headline_rule: 'weighted_per_case' }))).toBe('weighted');
    expect(headlineRuleOf(run({}))).toBe('plain');
  });

  it('reads Met and Missed only from a decided target on a scored result', () => {
    expect(targetVerdict(result({ target_met: true }))).toBe('met');
    expect(targetVerdict(result({ target_met: false, normalized_score: 0 }))).toBe('missed');
    expect(targetVerdict(result({ target_met: null }))).toBeUndefined();
    expect(targetVerdict(result({ status: 'error', target_met: false }))).toBeUndefined();
  });

  it('reads the limit a result ended at, and not the case-limit marker', () => {
    expect(endedAtLimit(result({ status: 'error', verdict: { error: 'x', limit: 'time' } }))).toBe('time');
    expect(endedAtLimit(result({ status: 'skipped', verdict: { error: 'x', limit: 'case' } }))).toBeUndefined();
    expect(endedAtLimit(result({ verdict: { score: 4 } }))).toBeUndefined();
  });

  it('summarises each dimension with its average, target and met count', () => {
    const summary = summarizeDimensions(
      run({
        dimensions: { '3': { name: 'french' }, '4': { name: 'correct' } },
        bindings: [
          { dimension_id: '3', target: 70, target_operator: '>=', weight: 2 },
          { dimension_id: '4', weight: 1 },
        ],
      }),
      [
        result({ id: 'a', dimension_id: '3', normalized_score: 0, target_met: false }),
        result({ id: 'b', dimension_id: '3', dataset_case_id: '11', normalized_score: 0, target_met: false }),
        result({ id: 'c', dimension_id: '3', dataset_case_id: '12', status: 'error', normalized_score: null }),
        result({ id: 'd', dimension_id: '4', normalized_score: 100, target_met: null }),
      ],
    );
    expect(summary).toEqual([
      { id: '3', name: 'french', target: '>= 70', average: 0, met: 0, decided: 2 },
      { id: '4', name: 'correct', target: undefined, average: 100, met: 0, decided: 0 },
    ]);
  });

  it('leaves the average empty when nothing was scored', () => {
    const [row] = summarizeDimensions(run({ dimensions: { '3': { name: 'x' } }, bindings: [{ dimension_id: '3' }] }), [
      result({ status: 'pending_human', normalized_score: null, target_met: null }),
    ]);
    expect(row?.average).toBeUndefined();
  });
});
