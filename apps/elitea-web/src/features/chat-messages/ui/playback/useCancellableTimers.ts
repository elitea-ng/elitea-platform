import { useCallback, useEffect, useMemo, useRef } from 'react';

export interface CancellableTimers {
  /** Runs `callback` after `delay` ms, unless the timers are cancelled first. */
  readonly after: (delay: number, callback: () => void) => void;
  readonly cancelAll: () => void;
}

/** Timers that end with the component: a pending one never updates a box that is gone. */
export function useCancellableTimers(): CancellableTimers {
  const pending = useRef(new Set<ReturnType<typeof setTimeout>>());

  const cancelAll = useCallback(() => {
    pending.current.forEach((timer) => clearTimeout(timer));
    pending.current.clear();
  }, []);

  const after = useCallback((delay: number, callback: () => void) => {
    const timer = setTimeout(() => {
      pending.current.delete(timer);
      callback();
    }, delay);
    pending.current.add(timer);
  }, []);

  useEffect(() => cancelAll, [cancelAll]);

  return useMemo(() => ({ after, cancelAll }), [after, cancelAll]);
}
