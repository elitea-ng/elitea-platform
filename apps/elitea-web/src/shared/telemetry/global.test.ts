import { describe, expect, it } from 'vitest';

import { isRoutineNoise } from './global';

describe('routine browser noise is not reported (ADR-0058 E9.3)', () => {
  it('skips a cancelled request, the ResizeObserver notice and an opaque script error', () => {
    expect(isRoutineNoise(new DOMException('The operation was aborted.', 'AbortError'))).toBe(true);
    const aborted = new Error('aborted');
    aborted.name = 'AbortError';
    expect(isRoutineNoise(aborted)).toBe(true);
    expect(isRoutineNoise('ResizeObserver loop completed with undelivered notifications.')).toBe(true);
    expect(isRoutineNoise(new Error('ResizeObserver loop limit exceeded'))).toBe(true);
    expect(isRoutineNoise('Script error.')).toBe(true);
  });

  it('keeps a real error', () => {
    expect(isRoutineNoise(new TypeError("Cannot read properties of undefined (reading 'id')"))).toBe(false);
    expect(isRoutineNoise('boom')).toBe(false);
    expect(isRoutineNoise({ reason: 'x' })).toBe(false);
  });
});
