import { describe, expect, it } from 'vitest';

import { getGetSecuritySignalAggregatesResponseMock } from '@/shared/api/generated/admin/admin.msw';

import { categoryColor, chartModel, severityTotals, signalTotal } from './securityOverviewModel';

describe('the Security signals overview model', () => {
  const example = getGetSecuritySignalAggregatesResponseMock();

  it('lays out every bucket of the range, empty ones as zero', () => {
    const model = chartModel(example);
    expect(model.rows).toHaveLength(24);
    expect(model.rows[0]?.bucketStart).toBe(Date.parse('2026-12-06T10:00:00Z'));
    expect(model.rows.at(-2)).toEqual({ bucketStart: Date.parse('2026-12-07T08:00:00Z'), counts: { prompt: 4 } });
    expect(model.rows.at(-1)).toEqual({ bucketStart: Date.parse('2026-12-07T09:00:00Z'), counts: { access: 2 } });
    expect(model.categories).toEqual(['access', 'prompt']);
    expect(model.totals).toEqual({ prompt: 4, access: 2 });
  });

  it('folds a category with no slot into other, and keeps the slots of the rest', () => {
    const model = chartModel({
      ...example,
      series: [
        { bucket_start: '2026-12-07T09:00:00Z', category: 'zeta', severity: 'low', count: 1 },
        { bucket_start: '2026-12-07T09:00:00Z', category: 'alpha', severity: 'low', count: 2 },
        { bucket_start: '2026-12-07T09:00:00Z', category: 'content', severity: 'high', count: 3 },
      ],
    });
    expect(model.categories).toEqual(['content', 'other']);
    expect(model.totals).toEqual({ content: 3, other: 3 });
    expect(model.otherMembers).toEqual(['alpha', 'zeta']);
    expect(categoryColor('other')).toBeUndefined();
    // Colour follows the category, not its rank among those present: each
    // known category has one slot, and no two share one.
    const known = ['access', 'content', 'platform', 'egress', 'tool', 'device', 'prompt'];
    const colours = known.map((category) => categoryColor(category));
    expect(colours.every((colour) => typeof colour === 'string')).toBe(true);
    expect(new Set(colours).size).toBe(known.length);
  });

  it('counts by severity and in total', () => {
    expect(severityTotals(example)).toEqual({ critical: 0, high: 4, medium: 2, low: 0, info: 0 });
    expect(signalTotal(example)).toBe(6);
  });

  it('draws every point the legend counts, on a bucket width or start off the grid', () => {
    const model = chartModel({
      ...example,
      bucket: '5m',
      series: [{ bucket_start: '2026-12-07T09:05:00Z', category: 'prompt', severity: 'high', count: 12 }],
    });
    const drawn = model.rows.reduce((sum, row) => sum + (row.counts['prompt'] ?? 0), 0);
    expect(drawn).toBe(model.totals['prompt']);
    const starts = model.rows.map((row) => row.bucketStart);
    expect(starts).toEqual(starts.toSorted((a, b) => a - b));
  });

  it('leaves out a severity this build does not know, even a name of Object.prototype', () => {
    const totals = severityTotals({
      ...example,
      series: [
        { bucket_start: '2026-12-07T09:00:00Z', category: 'access', severity: 'toString', count: 3 },
        { bucket_start: '2026-12-07T09:00:00Z', category: 'access', severity: 'high', count: 1 },
      ],
    });
    expect(totals).toEqual({ critical: 0, high: 1, medium: 0, low: 0, info: 0 });
  });
});
