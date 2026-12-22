import { describe, expect, it } from 'vitest';

import { formatBilled } from './insightsFormat';

const calls = { reason: undefined, billedCalls: 1, expectedCalls: 1 };

describe('formatBilled', () => {
  it('never shows a non-zero amount as zero', () => {
    expect(formatBilled({ state: 'settled', usd: 0.00001, ...calls })).toBe('Settled: $0.00001 billed');
    expect(formatBilled({ state: 'settled', usd: 0, ...calls })).toBe('Settled: $0.00 billed');
  });

  it('gives a reason it does not know the plain word', () => {
    expect(formatBilled({ state: 'unknown', usd: undefined, ...calls, reason: 'evaluation.cost_later' })).toBe('Unknown');
  });
});
