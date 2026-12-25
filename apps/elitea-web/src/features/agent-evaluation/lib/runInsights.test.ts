import { describe, expect, it } from 'vitest';

import type { EvalRunResult } from '@/shared/api/generated/model';

import {
  caseTurns,
  percentile,
  summarizeEfficiency,
} from './runInsights';

function result(caseId: string, dimensionId: string, normalized: number | null, evidence: Record<string, unknown> = {}): EvalRunResult {
  return {
    id: `${caseId}-${dimensionId}`,
    run_id: '00000001-0000-4000-8001-000000000000',
    dataset_case_id: caseId,
    dimension_id: dimensionId,
    status: normalized === null ? 'error' : 'ok',
    native_score: normalized,
    normalized_score: normalized,
    evidence,
  };
}

describe('caseTurns', () => {
  it('collapses the rows of a case into one turn and keeps the recorded latency', () => {
    const turns = caseTurns([
      result('a', '00000001-0000-4000-8001-000000000000', 80, { agent_latency_ms: 1200 }),
      result('a', '2', 70, { agent_latency_ms: 1200 }),
      result('b', '00000001-0000-4000-8001-000000000000', 60, { agent_latency_ms: 300, agent_timed_out: true }),
    ]);
    expect(turns).toEqual([
      { caseId: 'a', latencyMs: 1200, timedOut: false },
      { caseId: 'b', latencyMs: 300, timedOut: true },
    ]);
  });

  // A run scored before latency was recorded must not read as "answered in 0 ms".
  it('leaves latency undefined when the evidence has none', () => {
    expect(caseTurns([result('a', '00000001-0000-4000-8001-000000000000', 80)])).toEqual([{ caseId: 'a', latencyMs: undefined, timedOut: false }]);
    const efficiency = summarizeEfficiency(caseTurns([result('a', '00000001-0000-4000-8001-000000000000', 80)]), undefined);
    expect(efficiency.p50Ms).toBeUndefined();
    expect(efficiency.measuredCases).toBe(0);
  });
});

describe('percentile', () => {
  it('uses the nearest rank', () => {
    const values = [10, 20, 30, 40, 50, 60, 70, 80, 90, 100];
    expect(percentile(values, 0.5)).toBe(50);
    expect(percentile(values, 0.95)).toBe(100);
    expect(percentile([], 0.5)).toBeUndefined();
  });
});

describe('summarizeEfficiency', () => {
  it('derives per-case tokens and cost from the analytics totals', () => {
    const turns = caseTurns([result('a', '00000001-0000-4000-8001-000000000000', 80, { agent_latency_ms: 100 }), result('b', '00000001-0000-4000-8001-000000000000', 80, { agent_latency_ms: 300, agent_timed_out: true })]);
    const efficiency = summarizeEfficiency(turns, {
      run_id: '00000001-0000-4000-8001-000000000000',
      application_id: '00000001-0000-4000-8001-000000000000',
      application_version_id: '00000001-0000-4000-8001-000000000000',
      status: 'finished',
      created_by: '00000001-0000-4000-8001-000000000000',
      created_at: '2026-11-01T00:00:00Z',
      available: true,
      totals: { llm_calls: 4, prompt_tokens: 600, completion_tokens: 400, total_tokens: 1000, errors: 0, avg_duration_ms: 1, unpriced_calls: 0, total_cost: 0.5 },
    });
    expect(efficiency).toMatchObject({ p50Ms: 100, p95Ms: 300, timeouts: 1, tokensPerCase: 500, costPerCase: { state: 'estimate', usd: 0.25 } });
  });

  it('takes the final-answer p50 over the finished cases whose last model step is known', () => {
    const turns = caseTurns([
      result('a', '00000001-0000-4000-8001-000000000000', 80, { agent_latency_ms: 9000, final_answer_ms: 100 }),
      result('b', '00000001-0000-4000-8001-000000000000', 80, { agent_latency_ms: 9000, final_answer_ms: 300 }),
      result('c', '00000001-0000-4000-8001-000000000000', 80, { agent_latency_ms: 9000 }),
      result('d', '00000001-0000-4000-8001-000000000000', 80, { agent_latency_ms: 9000, final_answer_ms: 1, agent_timed_out: true }),
    ]);
    expect(summarizeEfficiency(turns, undefined)).toMatchObject({ finalAnswerP50Ms: 100, finalAnswerCases: 2, totalCases: 4 });
    expect(summarizeEfficiency(caseTurns([result('a', '00000001-0000-4000-8001-000000000000', 80)]), undefined).finalAnswerP50Ms).toBeUndefined();
  });

  it('reads no cost from an unavailable analytics answer', () => {
    const efficiency = summarizeEfficiency(caseTurns([result('a', '00000001-0000-4000-8001-000000000000', 80)]), {
      run_id: '00000001-0000-4000-8001-000000000000', application_id: '00000001-0000-4000-8001-000000000000', application_version_id: '00000001-0000-4000-8001-000000000000', status: 'finished', created_by: '00000001-0000-4000-8001-000000000000',
      created_at: '2026-11-01T00:00:00Z', available: false, unavailable_reason: 'log_pruned',
    });
    expect(efficiency.tokensPerCase).toBeUndefined();
    expect(efficiency.costPerCase).toBeUndefined();
  });
});
