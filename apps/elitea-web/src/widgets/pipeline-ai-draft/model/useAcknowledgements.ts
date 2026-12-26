import { useCallback, useMemo, useState } from 'react';

/**
 * The per-item acknowledgements of a reach list. None is ticked to begin with
 * and nothing ticks one for the person. The set belongs to one draft: the
 * dialog resets it whenever a new click starts, so an answer to one list is
 * never carried over to another.
 */
export interface Acknowledgements {
  readonly acknowledged: ReadonlySet<string>;
  readonly toggle: (id: string) => void;
  /** Clears every tick: a new draft starts with none. */
  readonly reset: () => void;
  /** True when every id of `ids` is ticked (and vacuously when there are none). */
  readonly allOf: (ids: readonly string[]) => boolean;
}

export function useAcknowledgements(): Acknowledgements {
  const [acknowledged, setAcknowledged] = useState<ReadonlySet<string>>(() => new Set());
  const toggle = useCallback((id: string) => {
    setAcknowledged((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }, []);
  const reset = useCallback(() => setAcknowledged(new Set()), []);
  const allOf = useCallback((ids: readonly string[]) => ids.every((id) => acknowledged.has(id)), [acknowledged]);
  return useMemo(() => ({ acknowledged, toggle, reset, allOf }), [acknowledged, toggle, reset, allOf]);
}
