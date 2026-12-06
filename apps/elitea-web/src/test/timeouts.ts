/**
 * [#coverage-pool] Per-test time budgets, scaled for coverage runs.
 *
 * Coverage instrumentation makes this suite 2-3x slower on the self-hosted
 * 4-vCPU pool, so a budget sized for a plain run times out a slow-but-correct
 * test there. vitest.config.ts works out one multiplier for the run (3 under
 * `--coverage`, 1 otherwise, or `VITEST_TIMEOUT_SCALE` when it is set) and
 * hands it to the workers as `VITEST_TIMEOUT_SCALE`. Every explicit budget in a
 * test file (`it(..., testTimeout(30_000))`, `{ timeout: testTimeout(N) }`,
 * `vi.setConfig({ testTimeout: testTimeout(N) })`) and every testing-library
 * `asyncUtilTimeout` goes through here, so it keeps its ratio to the
 * config-level `testTimeout`. Outside coverage the scale is 1 and nothing
 * changes.
 *
 * A `{ timeout }` passed to one `findBy*`/`waitFor` call REPLACES the scaled
 * `asyncUtilTimeout` for that call. A wait returns as soon as its assertion
 * holds, but its timeout is still a ceiling: a literal one stays the same under
 * coverage while the page it waits for gets 2-3x slower (EditApplication's
 * writer-controls test, PR 3269 CI). Pass none, or pass `testTimeout(N)`.
 */

/** Parses a scale value. Anything that is not a finite number of at least 1 reads as 1. */
export function parseTimeoutScale(raw: unknown): number {
  if (typeof raw !== 'string' || raw.trim() === '') return 1;
  const scale = Number(raw);
  return Number.isFinite(scale) && scale >= 1 ? scale : 1;
}

/** `ms` multiplied by this run's scale (`VITEST_TIMEOUT_SCALE`, default 1). */
export function testTimeout(ms: number): number {
  return Math.round(ms * parseTimeoutScale(import.meta.env.VITEST_TIMEOUT_SCALE));
}

/**
 * The budget of a full ChatBox/MSW integration journey (a whole chat with
 * router, stream replay and dialogs). One takes about 2 s locally and up to
 * about 25 s under coverage on a busy 5-way shard, so this budget is already
 * sized for coverage and is used as is, not through {@link testTimeout}.
 */
export const INTEGRATION_TIMEOUT_MS = 60_000;
