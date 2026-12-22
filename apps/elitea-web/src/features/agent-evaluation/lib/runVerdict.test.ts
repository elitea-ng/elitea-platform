import { describe, expect, it } from 'vitest';

import { COUNT_NOISE, LATENCY_NOISE, enoughCases, judgeChange, requiredCases } from './runVerdict';

describe('judgeChange: latency noise rule (within 15% or 2 s)', () => {
  // The journey of issue 4152: 13.8 s to 22.1 s is +60%, outside both bands.
  it('calls +60% and +8.3 s Worse, with the percent', () => {
    const change = judgeChange(22_100, 13_800, LATENCY_NOISE);
    expect(change.verdict).toBe('worse');
    expect(Math.round(change.percent ?? 0)).toBe(60);
    expect(change.delta).toBe(8300);
  });

  it('calls a change within 15% noise, even above 2 s', () => {
    expect(judgeChange(34_000, 30_000, LATENCY_NOISE).verdict).toBe('within_noise');
  });

  it('calls a change within 2 s noise, even above 15%', () => {
    // +1.9 s is +190% of 1 s.
    expect(judgeChange(2_900, 1_000, LATENCY_NOISE).verdict).toBe('within_noise');
  });

  it('puts the band edges inside the noise', () => {
    expect(judgeChange(3_000, 1_000, LATENCY_NOISE).verdict).toBe('within_noise');
    expect(judgeChange(3_001, 1_000, LATENCY_NOISE).verdict).toBe('worse');
    expect(judgeChange(115_000, 100_000, LATENCY_NOISE).verdict).toBe('within_noise');
    expect(judgeChange(115_001, 100_000, LATENCY_NOISE).verdict).toBe('worse');
  });

  it('calls a large drop Better', () => {
    expect(judgeChange(10_000, 30_000, LATENCY_NOISE).verdict).toBe('better');
  });

  it('calls equal values Unchanged, not noise', () => {
    expect(judgeChange(5_000, 5_000, LATENCY_NOISE).verdict).toBe('unchanged');
    expect(judgeChange(0, 0, LATENCY_NOISE).verdict).toBe('unchanged');
  });
});

describe('judgeChange: counts have no absolute floor', () => {
  it('judges tokens by percent alone', () => {
    expect(judgeChange(145_946, 97_506, COUNT_NOISE).verdict).toBe('worse');
    expect(judgeChange(100, 98, COUNT_NOISE).verdict).toBe('within_noise');
    // +1 tool call from 3 is +33%: a change, not noise.
    expect(judgeChange(4, 3, COUNT_NOISE).verdict).toBe('worse');
  });

  it('has no percent against a reference of 0, and calls a rise from 0 Worse', () => {
    const change = judgeChange(3, 0, COUNT_NOISE);
    expect(change.percent).toBeUndefined();
    expect(change.verdict).toBe('worse');
  });
});

describe('judgeChange: a missing value never yields a verdict', () => {
  it.each([
    [undefined, 5],
    [5, undefined],
    [null, 5],
    [5, null],
    [Number.NaN, 5],
    [5, Number.POSITIVE_INFINITY],
    [undefined, undefined],
  ])('%s against %s is Not comparable', (current, previous) => {
    const change = judgeChange(current, previous, LATENCY_NOISE);
    expect(change.verdict).toBe('not_comparable');
    expect(change.delta).toBeUndefined();
    expect(change.percent).toBeUndefined();
  });
});

describe('the overlap rule', () => {
  it('needs at least 5 cases and half of the run', () => {
    expect(requiredCases(10)).toBe(5);
    expect(requiredCases(20)).toBe(10);
    expect(requiredCases(7)).toBe(5);
    expect(enoughCases(3, 10)).toBe(false);
    expect(enoughCases(5, 10)).toBe(true);
    expect(enoughCases(9, 20)).toBe(false);
  });

  it('needs every case of a run too small for 5', () => {
    expect(requiredCases(3)).toBe(3);
    expect(enoughCases(3, 3)).toBe(true);
    expect(enoughCases(2, 3)).toBe(false);
  });

  it('never judges an empty run', () => {
    expect(enoughCases(0, 0)).toBe(false);
  });
});
