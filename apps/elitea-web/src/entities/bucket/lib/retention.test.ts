import { describe, expect, it } from 'vitest';

import { daysToRetention, retentionText, retentionToDays } from './retention';

/* #4076: the server stores days; the form offers days, weeks, months and years. */
describe('bucket retention units', () => {
  it('converts a period to whole days', () => {
    expect(retentionToDays(20, 'days')).toBe(20);
    expect(retentionToDays(2, 'weeks')).toBe(14);
    expect(retentionToDays(3, 'months')).toBe(90);
    expect(retentionToDays(2, 'years')).toBe(730);
  });

  it('reads stored days back in the largest unit that fits exactly', () => {
    expect(daysToRetention(7)).toEqual({ value: 1, measure: 'weeks' });
    expect(daysToRetention(20)).toEqual({ value: 20, measure: 'days' });
    expect(daysToRetention(90)).toEqual({ value: 3, measure: 'months' });
    expect(daysToRetention(730)).toEqual({ value: 2, measure: 'years' });
  });

  it('never changes the stored days on a round trip', () => {
    for (let days = 1; days <= 1100; days += 1) {
      const { value, measure } = daysToRetention(days);
      expect(retentionToDays(value, measure)).toBe(days);
    }
  });

  it('names the unit and the exact days in the bucket info', () => {
    expect(retentionText(null)).toBe('No expiration');
    expect(retentionText(1)).toBe('1 day');
    expect(retentionText(20)).toBe('20 days');
    expect(retentionText(7)).toBe('1 week (7 days)');
    expect(retentionText(730)).toBe('2 years (730 days)');
  });
});
