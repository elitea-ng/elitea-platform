/**
 * The verdict on a change between two runs, and the noise rule behind it
 * (issues 4152, 4150, 4151, 4153). ONE function, used by every row of the
 * comparison card and by the "Slower than reference" badge, so no two figures
 * can be judged by different rules.
 *
 * THE RULE (the same one v1 states in its panel):
 *   - Latency (p50, p95): a change within +/-15% of the reference value, or
 *     within 2 seconds, is noise.
 *   - Agent tokens, agent cost, tool calls: a change within +/-15% is noise.
 *     These have no absolute floor: 2 s means nothing for a token count.
 *   - Equal values are Unchanged, whatever the rule.
 *   - Outside the band, a lower value is Better and a higher one Worse. All of
 *     these figures are costs, so lower is better.
 *
 * ABSENCE IS NOT A VERDICT. A missing, null, non-finite or Unknown value gives
 * Not comparable, never Unchanged and never a verdict made from a guess. A run
 * that matched too few cases of the reference gives Not comparable too (see
 * `enoughCases`).
 */

export type Verdict = 'better' | 'worse' | 'within_noise' | 'unchanged' | 'not_comparable';

export interface NoiseRule {
  /** The fraction of the reference value that counts as noise (0.15 is 15%). */
  readonly relative: number;
  /** A change this small, in the metric's own unit, is noise whatever its percent. */
  readonly absolute?: number | undefined;
}

export const LATENCY_NOISE: NoiseRule = { relative: 0.15, absolute: 2000 };
export const COUNT_NOISE: NoiseRule = { relative: 0.15 };

/** A run must match at least this many cases of the reference to be judged. */
const MIN_MATCHED_CASES = 5;

export interface Change {
  readonly current: number | undefined;
  readonly previous: number | undefined;
  /** `current - previous`; `undefined` when either side is missing. */
  readonly delta: number | undefined;
  /** The change as a percent of the reference; `undefined` when the reference is 0 or a side is missing. */
  readonly percent: number | undefined;
  readonly verdict: Verdict;
}

function present(value: number | null | undefined): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}

/**
 * How many of a run's `total` cases must be matched (or measured) before the
 * run is judged: at least half of the run and at least 5 cases. A run of fewer
 * than 5 cases needs every one of them, since "at least 5" cannot be met.
 */
export function requiredCases(total: number): number {
  return Math.max(Math.ceil(total / 2), Math.min(MIN_MATCHED_CASES, total));
}

export function enoughCases(count: number, total: number): boolean {
  return total > 0 && count >= requiredCases(total);
}

function withinNoise(delta: number, previous: number, rule: NoiseRule): boolean {
  const size = Math.abs(delta);
  if (rule.absolute !== undefined && size <= rule.absolute) return true;
  return previous > 0 && size / previous <= rule.relative;
}

/** The change from `previous` (the reference) to `current`, and its verdict. Lower is better. */
export function judgeChange(
  current: number | null | undefined,
  previous: number | null | undefined,
  rule: NoiseRule,
): Change {
  if (!present(current) || !present(previous)) {
    return {
      current: present(current) ? current : undefined,
      previous: present(previous) ? previous : undefined,
      delta: undefined,
      percent: undefined,
      verdict: 'not_comparable',
    };
  }
  const delta = current - previous;
  const percent = previous === 0 ? undefined : (delta / previous) * 100;
  if (delta === 0) return { current, previous, delta, percent, verdict: 'unchanged' };
  if (withinNoise(delta, previous, rule)) return { current, previous, delta, percent, verdict: 'within_noise' };
  return { current, previous, delta, percent, verdict: delta > 0 ? 'worse' : 'better' };
}

/** A change that cannot be judged, with whatever values are known. */
export function notComparable(current?: number, previous?: number): Change {
  return { current, previous, delta: undefined, percent: undefined, verdict: 'not_comparable' };
}
