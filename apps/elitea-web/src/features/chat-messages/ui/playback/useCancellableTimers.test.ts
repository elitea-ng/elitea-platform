import { renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useCancellableTimers } from './useCancellableTimers';

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

describe('useCancellableTimers', () => {
  it('runs the callback once after the delay', () => {
    const callback = vi.fn();
    const { result } = renderHook(() => useCancellableTimers());
    result.current.after(1000, callback);
    vi.advanceTimersByTime(999);
    expect(callback).not.toHaveBeenCalled();
    vi.advanceTimersByTime(5000);
    expect(callback).toHaveBeenCalledTimes(1);
  });

  it('cancels a pending callback when the component goes away', () => {
    const callback = vi.fn();
    const { result, unmount } = renderHook(() => useCancellableTimers());
    result.current.after(1000, callback);
    unmount();
    vi.advanceTimersByTime(5000);
    expect(callback).not.toHaveBeenCalled();
  });

  it('cancels every pending callback on request, and takes new ones after that', () => {
    const old = vi.fn();
    const next = vi.fn();
    const { result } = renderHook(() => useCancellableTimers());
    result.current.after(1000, old);
    result.current.after(2000, old);
    result.current.cancelAll();
    result.current.after(1000, next);
    vi.advanceTimersByTime(5000);
    expect(old).not.toHaveBeenCalled();
    expect(next).toHaveBeenCalledTimes(1);
  });
});
