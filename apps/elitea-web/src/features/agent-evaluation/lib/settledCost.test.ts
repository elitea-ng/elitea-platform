import { describe, expect, it } from 'vitest';

import { costOf } from './settledCost';

const figures = { llm_calls: 1, prompt_tokens: 1, completion_tokens: 1, total_tokens: 2, errors: 0, avg_duration_ms: 1, unpriced_calls: 0, total_cost: 0.5 };
const calls = { expected_calls: 3, billed_calls: 1 };

describe('costOf', () => {
  it('is the billed amount, not the estimate, once settled', () => {
    expect(costOf({ state: 'evaluation.cost_settled', billed_nano_usd: 12_000_000, ...calls }, figures)).toMatchObject({ state: 'settled', usd: 0.012 });
    expect(costOf({ state: 'evaluation.cost_settled', billed_nano_usd: 0, ...calls }, figures)).toMatchObject({ state: 'settled', usd: 0 });
  });

  it('has no amount while settling or unknown, and never falls back to the estimate', () => {
    expect(costOf({ state: 'evaluation.cost_settling', ...calls }, figures)).toMatchObject({ state: 'settling', usd: undefined, billedCalls: 1, expectedCalls: 3 });
    expect(costOf({ state: 'evaluation.cost_unknown', reason: 'evaluation.cost_unpriced', ...calls }, figures)).toMatchObject({
      state: 'unknown',
      usd: undefined,
      reason: 'evaluation.cost_unpriced',
    });
  });

  it('reads a state it does not know, and a settled cost with no amount, as unknown', () => {
    expect(costOf({ state: 'evaluation.cost_later', ...calls }, figures).state).toBe('unknown');
    expect(costOf({ state: 'evaluation.cost_settled', ...calls }, figures)).toMatchObject({ state: 'unknown', usd: undefined });
  });

  it('uses the estimate only for a server that sends no settlement, and only when every call is priced', () => {
    expect(costOf(undefined, figures)).toMatchObject({ state: 'estimate', usd: 0.5 });
    expect(costOf(undefined, { ...figures, unpriced_calls: 1 }).usd).toBeUndefined();
  });
});
