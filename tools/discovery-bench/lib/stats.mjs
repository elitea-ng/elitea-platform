// The numbers of a result. Every share has an interval over its jobs, and every
// figure that is not a share has one over its samples. The generator is seeded,
// so a result and its report are the same every time they are made.
import { generator } from './rng.mjs';

export const mean = (values) => (values.length === 0 ? null : values.reduce((a, b) => a + b, 0) / values.length);

/** The p-th percentile (0 to 100) by linear interpolation between the closest ranks. */
export function percentile(values, p) {
  if (values.length === 0) return null;
  const sorted = [...values].sort((a, b) => a - b);
  const rank = (p / 100) * (sorted.length - 1);
  const low = Math.floor(rank);
  const high = Math.ceil(rank);
  return sorted[low] + (sorted[high] - sorted[low]) * (rank - low);
}

/** The Wilson interval of a share, `successes` of `n`. z = 1.96 gives 95 %. */
export function wilson(successes, n, z = 1.96) {
  if (n === 0) return null;
  const p = successes / n;
  const z2 = z * z;
  const centre = (p + z2 / (2 * n)) / (1 + z2 / n);
  const half = (z * Math.sqrt((p * (1 - p)) / n + z2 / (4 * n * n))) / (1 + z2 / n);
  return [Math.max(0, centre - half), Math.min(1, centre + half)];
}

/** The 95 % interval of `statistic` over `items`, by resampling them. */
export function bootstrap(items, statistic, { rounds = 1000, seed = 20261231 } = {}) {
  if (items.length < 2) return null;
  const random = generator(seed);
  const values = [];
  for (let round = 0; round < rounds; round++) {
    const sample = Array.from({ length: items.length }, () => items[Math.floor(random() * items.length)]);
    const value = statistic(sample);
    if (Number.isFinite(value)) values.push(value);
  }
  if (values.length < rounds / 2) return null;
  values.sort((a, b) => a - b);
  return [values[Math.floor(values.length * 0.025)], values[Math.ceil(values.length * 0.975) - 1]];
}

/** A share of `flags` (booleans) with its Wilson interval. */
export function share(flags) {
  const n = flags.length;
  const k = flags.filter(Boolean).length;
  return { n, value: n === 0 ? null : k / n, interval: wilson(k, n) };
}
