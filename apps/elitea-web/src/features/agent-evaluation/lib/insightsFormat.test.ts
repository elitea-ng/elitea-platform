import { describe, expect, it } from 'vitest';

import { formatSmallUsd } from '@/shared/lib/money';

import { formatBilled } from './insightsFormat';

const calls = { reason: undefined, billedCalls: 1, expectedCalls: 1 };

describe('formatBilled', () => {
  it('never shows a non-zero amount as zero', () => {
    expect(formatBilled({ state: 'settled', usd: 0.00001, ...calls })).toBe(`Settled: ${formatSmallUsd(0.00001)} billed`);
    expect(formatSmallUsd(0.00001)).toContain('0.00001');
    expect(formatBilled({ state: 'settled', usd: 0, ...calls })).toBe(`Settled: ${formatSmallUsd(0)} billed`);
  });

  it('gives a reason it does not know the plain word', () => {
    expect(formatBilled({ state: 'unknown', usd: undefined, ...calls, reason: 'evaluation.cost_later' })).toBe('Unknown');
  });
});
