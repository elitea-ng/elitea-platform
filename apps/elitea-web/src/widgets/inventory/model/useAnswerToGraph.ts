/**
 * An Ask answer's entities land on the canvas (#3972): when a new answer
 * arrives while the Graph tab is open, its `entities` merge into the explored
 * graph and are ringed, and the canvas brings them into view — with the Ask
 * panel still open beside it.
 *
 * ONLY A NEW ANSWER, told by the controller's `answered` turn — a new object
 * per answer — not by the transcript's length: a resumed conversation can
 * also grow the transcript by one, and redrawing the canvas from an old
 * answer the user did not just ask would be a surprise. An answer that
 * arrives while the Graph tab is closed is consumed, not replayed when the
 * tab opens.
 */
import { useEffect, useRef } from 'react';

import type { AskTurn } from '@/features/inventory-chat';

export function useAnswerToGraph(
  answered: AskTurn | null,
  merge: ((ids: readonly string[]) => void) | null,
): void {
  const handled = useRef(answered);
  useEffect(() => {
    if (answered === handled.current) return;
    handled.current = answered;
    const ids = answered?.entityIds ?? [];
    if (merge !== null && ids.length > 0) merge(ids);
  }, [answered, merge]);
}
