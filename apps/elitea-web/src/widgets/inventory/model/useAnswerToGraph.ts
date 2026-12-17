/**
 * An Ask answer's entities land on the canvas (#3972): when a new answer
 * arrives while the Graph tab is open, its `entities` merge into the explored
 * graph and are ringed, and the canvas brings them into view — with the Ask
 * panel still open beside it.
 *
 * ONLY A NEW ANSWER. A resumed conversation adopts many turns at once; it
 * changes the transcript, and redrawing the canvas from an old answer the
 * user did not just ask would be a surprise.
 */
import { useEffect, useRef } from 'react';

import type { AskTurn } from '@/features/inventory-chat';

export function useAnswerToGraph(
  turns: readonly AskTurn[],
  merge: ((ids: readonly string[]) => void) | null,
): void {
  const seen = useRef(turns.length);
  useEffect(() => {
    const previous = seen.current;
    seen.current = turns.length;
    if (merge === null || turns.length !== previous + 1) return;
    const ids = turns.at(-1)?.entityIds ?? [];
    if (ids.length > 0) merge(ids);
  }, [turns, merge]);
}
