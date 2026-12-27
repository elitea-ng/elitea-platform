/**
 * The numbers of the Security signals overview (ADR-0058 decision 9, E5.3,
 * issue 2405), computed from `GET /console/security_signals/aggregates`. Pure
 * functions, so the page renders what they return and a table test pins
 * them.
 *
 * Colour follows the category, never its rank: each category of
 * `CHART_CATEGORIES` owns a fixed slot of `./securityChartPalette.json`, and
 * every other category folds into "other", so a new or a quiet category
 * never repaints the others. Colour values live in the JSON file, not as
 * literals here (`elitea/no-raw-color`, as `./auditFormat.ts`).
 */
import chartPalette from './securityChartPalette.json';

import type { SecuritySignalAggregates } from './api/adminSecuritySignalsApi';

/** The categories with a slot of their own, in slot order; the others are `other`. */
const CHART_CATEGORIES = ['access', 'content', 'platform', 'egress', 'tool', 'device', 'prompt'] as const;

export const OTHER_CATEGORY = 'other';

/** The severities, most severe first. */
export const SIGNAL_SEVERITIES = ['critical', 'high', 'medium', 'low', 'info'] as const;

/** The colour of a chart category's slot; `undefined` for `other`, which takes the neutral role. */
export function categoryColor(category: string): string | undefined {
  const slot = (CHART_CATEGORIES as readonly string[]).indexOf(category);
  return slot < 0 ? undefined : chartPalette.slots[slot];
}

/** The chart category a signal category is counted under. */
function chartCategory(category: string): string {
  return (CHART_CATEGORIES as readonly string[]).includes(category) ? category : OTHER_CATEGORY;
}

const BUCKET_MS: Readonly<Record<string, number>> = {
  '15m': 15 * 60_000,
  '1h': 60 * 60_000,
  '6h': 6 * 60 * 60_000,
  '1d': 24 * 60 * 60_000,
};

/** The server aligns its buckets on UTC midnight of 2001-01-01. */
const BUCKET_ORIGIN = Date.UTC(2001, 0, 1);

/** One bar: the bucket start and the count of each chart category. */
interface ChartRow {
  readonly bucketStart: number;
  readonly counts: Readonly<Record<string, number>>;
}

export interface ChartModel {
  readonly rows: readonly ChartRow[];
  /** The chart categories that hold a signal, in slot order, `other` last. */
  readonly categories: readonly string[];
  /** Per chart category, the total over the range (the legend states it). */
  readonly totals: Readonly<Record<string, number>>;
  /** The signal categories folded into `other`, sorted. */
  readonly otherMembers: readonly string[];
}

function bucketStarts(since: number, until: number, width: number): number[] {
  const out: number[] = [];
  const first = BUCKET_ORIGIN + Math.floor((since - BUCKET_ORIGIN) / width) * width;
  for (let start = first; start < until; start += width) out.push(start);
  return out;
}

/** Every bucket of the range, empty ones as zero, so the bars keep their time positions. */
export function chartModel(aggregates: SecuritySignalAggregates): ChartModel {
  const width = BUCKET_MS[aggregates.bucket] ?? BUCKET_MS['1h']!;
  const byBucket = new Map<number, Record<string, number>>();
  const totals: Record<string, number> = {};
  const other = new Set<string>();
  for (const point of aggregates.series) {
    const key = chartCategory(point.category);
    if (key === OTHER_CATEGORY) other.add(point.category);
    const start = Date.parse(point.bucket_start);
    const counts = byBucket.get(start) ?? {};
    counts[key] = (counts[key] ?? 0) + point.count;
    byBucket.set(start, counts);
    totals[key] = (totals[key] ?? 0) + point.count;
  }
  // The grid of the range, plus every bucket a point names: a bucket width
  // this build does not know, or a start off the grid, is still drawn, so
  // the bars never hold less than the legend counts.
  const starts = new Set([...bucketStarts(Date.parse(aggregates.since), Date.parse(aggregates.until), width), ...byBucket.keys()]);
  const rows = [...starts].sort((a, b) => a - b).map((start) => ({ bucketStart: start, counts: byBucket.get(start) ?? {} }));
  const categories = [...CHART_CATEGORIES, OTHER_CATEGORY].filter((key) => (totals[key] ?? 0) > 0);
  return { rows, categories, totals, otherMembers: [...other].sort() };
}

/** The count of each severity over the range; a severity this build does not know is left out. */
export function severityTotals(aggregates: SecuritySignalAggregates): Readonly<Record<string, number>> {
  const totals: Record<string, number> = Object.fromEntries(SIGNAL_SEVERITIES.map((severity) => [severity, 0]));
  for (const point of aggregates.series) {
    if (Object.hasOwn(totals, point.severity)) totals[point.severity] = (totals[point.severity] ?? 0) + point.count;
  }
  return totals;
}

/** Every signal of the range. */
export function signalTotal(aggregates: SecuritySignalAggregates): number {
  return aggregates.series.reduce((sum, point) => sum + point.count, 0);
}
