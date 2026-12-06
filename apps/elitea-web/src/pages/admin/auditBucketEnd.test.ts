/**
 * A heatmap cell's drill-down window (ADR-0058 E10.7, issue 2479): a day
 * bucket is the viewer's local day, so on a daylight-saving change it is 23
 * or 25 hours long and the window must end at the next local midnight, not
 * 86400 seconds later. The zone is set for this file only.
 */
import { afterAll, beforeAll, describe, expect, it } from 'vitest';

import { bucketEnd } from './auditFormat';

let previous: string | undefined;

beforeAll(() => {
  previous = process.env['TZ'];
  process.env['TZ'] = 'America/New_York';
});

afterAll(() => {
  if (previous === undefined) delete process.env['TZ'];
  else process.env['TZ'] = previous;
});

const DAY = 86400;
const seconds = (iso: string): number => Date.parse(iso) / 1000;

describe('bucketEnd', () => {
  it('ends a 25-hour local day (DST ends) at the next local midnight', () => {
    // 1 Nov 2026 00:00 EDT = 04:00Z; 2 Nov 00:00 EST = 05:00Z.
    expect(bucketEnd(seconds('2026-11-01T04:00:00Z'), DAY)).toBe(seconds('2026-11-02T05:00:00Z'));
  });

  it('ends a 23-hour local day (DST starts) at the next local midnight', () => {
    // 8 Mar 2026 00:00 EST = 05:00Z; 9 Mar 00:00 EDT = 04:00Z.
    expect(bucketEnd(seconds('2026-03-08T05:00:00Z'), DAY)).toBe(seconds('2026-03-09T04:00:00Z'));
  });

  it('adds the interval to a sub-day bucket', () => {
    expect(bucketEnd(seconds('2026-11-01T05:00:00Z'), 3600)).toBe(seconds('2026-11-01T06:00:00Z'));
  });
});
