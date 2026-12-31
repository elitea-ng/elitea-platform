/**
 * resume.test.ts — the resume/backoff policy (issue #329).
 *
 * The assertions are pinned to what `internal/api/v2/executions/events.go`
 * actually accepts (`requestedCursor`: `Last-Event-ID` or a `cursor` query
 * parameter, parsed with `strconv.ParseUint`), not to a shape invented here.
 */
import { describe, expect, it } from 'vitest';

import { MAX_STREAM_RECONNECT_ATTEMPTS, OUTAGE_RETRY_MS, outageRetryDelayMs, streamReconnectDelayMs, withResumeCursor } from './resume';

/** A seeded generator (mulberry32): the same draws on every run. */
function seeded(seed: number): () => number {
  let state = seed;
  return () => {
    state = (state + 0x6d2b79f5) | 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

describe('streamReconnectDelayMs', () => {
  it('keeps the ladder of ceilings 1, 2, 4, 8 s and STOPS after four attempts', () => {
    const ceilings = [1, 2, 3, 4, 5, 6].map((attempt) => streamReconnectDelayMs(attempt, undefined, () => 0.999_999));
    expect(ceilings).toEqual([1_000, 2_000, 4_000, 8_000, undefined, undefined]);
    expect(MAX_STREAM_RECONNECT_ATTEMPTS).toBe(4);
  });

  it('is a full jitter: uniform from 0 up to the ceiling, never above it', () => {
    const random = seeded(7);
    for (let attempt = 1; attempt <= MAX_STREAM_RECONNECT_ATTEMPTS; attempt += 1) {
      const ceiling = Math.min(1_000 * 2 ** (attempt - 1), 8_000);
      const draws = Array.from({ length: 500 }, () => streamReconnectDelayMs(attempt, undefined, random) ?? -1);
      expect(Math.min(...draws)).toBeGreaterThanOrEqual(0);
      expect(Math.max(...draws)).toBeLessThanOrEqual(ceiling);
      // Spread: clients that lose one pod together do not come back together.
      expect(new Set(draws).size).toBeGreaterThan(100);
      expect(Math.max(...draws) - Math.min(...draws)).toBeGreaterThan(ceiling * 0.9);
    }
  });

  it('draws the lowest and the highest end of its range from the ends of the random source', () => {
    expect(streamReconnectDelayMs(3, undefined, () => 0)).toBe(0);
    expect(streamReconnectDelayMs(3, undefined, () => 0.999_999_999_9)).toBe(4_000);
  });

  it('never waits less than a Retry-After it was given, whatever the draw', () => {
    expect(streamReconnectDelayMs(1, 7, () => 0)).toBe(7_000);
    expect(streamReconnectDelayMs(4, 7, () => 0.999_999)).toBe(15_000);
    // 0, or a date already past (read as 0), is still a second: not an instant retry.
    expect(streamReconnectDelayMs(2, 0, () => 0)).toBe(1_000);
  });

  it('spreads clients that were all told the same Retry-After above it, not onto the same second', () => {
    const random = seeded(23);
    const draws = Array.from({ length: 500 }, () => streamReconnectDelayMs(3, 7, random) ?? -1);
    expect(Math.min(...draws)).toBeGreaterThanOrEqual(7_000);
    expect(Math.max(...draws)).toBeLessThanOrEqual(7_000 + 4_000);
    expect(new Set(draws).size).toBeGreaterThan(100);
  });

  it('gives up on a nonsensical attempt number rather than retrying immediately', () => {
    expect(streamReconnectDelayMs(0)).toBeUndefined();
    expect(streamReconnectDelayMs(-1)).toBeUndefined();
    expect(streamReconnectDelayMs(1.5)).toBeUndefined();
  });
});

describe('outageRetryDelayMs', () => {
  it('is a full jitter below 30 s, and never below a Retry-After', () => {
    const random = seeded(11);
    const draws = Array.from({ length: 500 }, () => outageRetryDelayMs(undefined, random));
    expect(Math.max(...draws)).toBeLessThanOrEqual(OUTAGE_RETRY_MS);
    expect(Math.max(...draws)).toBeGreaterThan(25_000);
    expect(Math.min(...draws)).toBeLessThan(5_000);
    expect(outageRetryDelayMs(45, () => 0)).toBe(45_000);
    expect(outageRetryDelayMs(45, () => 0.999_999)).toBe(45_000 + OUTAGE_RETRY_MS);
  });
});

describe('withResumeCursor', () => {
  it('asks the server to replay only what follows the cursor', () => {
    expect(withResumeCursor('/api/v2/executions/00000007-0000-4000-8001-000000000000/e1/events', '42')).toBe('/api/v2/executions/00000007-0000-4000-8001-000000000000/e1/events?cursor=42');
  });

  it('appends to a URL that already carries a query', () => {
    expect(withResumeCursor('/e/events?x=1', '42')).toBe('/e/events?x=1&cursor=42');
  });

  it('drops a non-numeric cursor instead of turning a recoverable drop into a 400', () => {
    // `strconv.ParseUint` fails on these and the route answers 400 "invalid
    // event cursor" — a permanent failure in place of a resumable one.
    expect(withResumeCursor('/e/events', 'abc')).toBe('/e/events');
    expect(withResumeCursor('/e/events', '1; DROP')).toBe('/e/events');
    expect(withResumeCursor('/e/events', '')).toBe('/e/events');
    expect(withResumeCursor('/e/events', null)).toBe('/e/events');
    expect(withResumeCursor('/e/events', undefined)).toBe('/e/events');
  });
});
