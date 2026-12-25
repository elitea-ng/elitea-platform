import { describe, expect, it } from 'vitest';

import type { AnalyticsEvaluationRun, EvalRunResult } from '@/shared/api/generated/model';

import { caseUsageRows } from './caseUsage';

const figures = (tokens: number) => ({ llm_calls: 1, prompt_tokens: tokens, completion_tokens: 0, total_tokens: tokens, errors: 0, avg_duration_ms: 1, unpriced_calls: 0 });

function analytics(extra: Partial<AnalyticsEvaluationRun> = {}): AnalyticsEvaluationRun {
  return {
    run_id: '00000001-0000-4000-8001-000000000000', application_id: '00000001-0000-4000-8001-000000000000', application_version_id: '00000001-0000-4000-8001-000000000000', status: 'finished', created_by: '00000001-0000-4000-8001-000000000000', created_at: '2026-11-01T00:00:00Z', available: true,
    totals: figures(66),
    by_case: [
      { case_id: 'a', agent: figures(10), judge: figures(1) },
      { case_id: 'b', agent: figures(20), judge: figures(2) },
      { case_id: 'z', agent: figures(30), judge: figures(3) },
    ],
    ...extra,
  };
}

const result = (caseId: string, evidence: Record<string, unknown> = {}): EvalRunResult => ({
  id: caseId, run_id: '00000001-0000-4000-8001-000000000000', dataset_case_id: caseId, dimension_id: '3', status: 'ok', native_score: 1, normalized_score: 1, evidence,
});

describe('caseUsageRows', () => {
  it('has every case, a timed-out one with its own usage, and adds up to the run', () => {
    const rows = caseUsageRows([result('a', { input: 'question' }), result('b', { agent_timed_out: true }), result('c')], analytics());
    expect(rows.map((row) => [row.caseId, row.timedOut, row.usage?.agent.total_tokens])).toEqual([
      ['a', false, 10],
      ['b', true, 20],
      ['c', false, undefined],
      ['z', false, 30],
    ]);
    expect(rows[0]?.input).toBe('question');
    const sum = rows.reduce((total, row) => total + (row.usage?.agent.total_tokens ?? 0) + (row.usage?.judge.total_tokens ?? 0), 0);
    expect(sum).toBe(analytics().totals?.total_tokens);
  });

  it('gives no row to a case that a cut list left out, and none when the figures are not available', () => {
    expect(caseUsageRows([result('a'), result('c')], analytics({ by_case_truncated: true })).map((row) => row.caseId)).toEqual(['a', 'b', 'z']);
    expect(caseUsageRows([result('a')], analytics({ available: false }))).toEqual([]);
    expect(caseUsageRows([result('a')], undefined)).toEqual([]);
  });
});
