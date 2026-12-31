/**
 * `Retry-After` of a failed response (ADR-0076 S7a, issue 4861): read for a 429 and
 * a 503, as delta seconds or as an HTTP date; the retry of a query and of a
 * stream never goes below it.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { httpFailure, resetSupportRefForTests } from './supportRef';

function failureOf(status: number, retryAfter?: string): { retryAfterSeconds?: number } {
  const headers = retryAfter === undefined ? {} : { 'Retry-After': retryAfter };
  return httpFailure(new Response(null, { status, headers }), undefined);
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date('2026-12-30T10:00:00Z'));
});
afterEach(() => {
  vi.useRealTimers();
  resetSupportRefForTests();
});

describe('retryAfterSeconds of an http failure', () => {
  it('is read for a 429 and, since issue 4861, for a 503', () => {
    expect(failureOf(429, '7').retryAfterSeconds).toBe(7);
    expect(failureOf(503, '7').retryAfterSeconds).toBe(7);
  });

  it('is read in its date form, in whole seconds from now (rounded up)', () => {
    expect(failureOf(503, 'Wed, 30 Dec 2026 10:00:09 GMT').retryAfterSeconds).toBe(9);
    expect(failureOf(429, 'Wed, 30 Dec 2026 10:00:09 GMT').retryAfterSeconds).toBe(9);
  });

  it('is 0 for a date already past', () => {
    expect(failureOf(503, 'Wed, 30 Dec 2026 09:00:00 GMT').retryAfterSeconds).toBe(0);
  });

  it('is absent for any other status, for a header that is neither form, and for no header', () => {
    expect(failureOf(500, '7')).not.toHaveProperty('retryAfterSeconds');
    expect(failureOf(503, 'soon')).not.toHaveProperty('retryAfterSeconds');
    expect(failureOf(503, '-3')).not.toHaveProperty('retryAfterSeconds');
    expect(failureOf(503, '1.5')).not.toHaveProperty('retryAfterSeconds');
    expect(failureOf(429)).not.toHaveProperty('retryAfterSeconds');
  });
});
