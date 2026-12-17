/**
 * Bring a selection made ELSEWHERE into view on the canvas (#3972): the
 * Nodes list, a citation, the Entities tab. A selection made ON the canvas
 * is not centred: the node is where the user clicked it, and sliding the
 * view away from the pointer (twice, for a double-click expand) is the
 * canvas fighting the user.
 *
 * Answers the function the canvas's own select goes through, which marks
 * the selection as the canvas's.
 */
import { useCallback, useEffect, useRef } from 'react';

export function useCentreOnSelection(
  selectedId: string | null,
  centre: (id: string) => void,
  select: (id: string | null) => void,
): (id: string | null) => void {
  const pickedOnCanvas = useRef<string | null>(null);
  const centreRef = useRef(centre);
  centreRef.current = centre;

  useEffect(() => {
    const fromCanvas = selectedId !== null && selectedId === pickedOnCanvas.current;
    pickedOnCanvas.current = null;
    if (selectedId !== null && !fromCanvas) centreRef.current(selectedId);
  }, [selectedId]);

  return useCallback(
    (id: string | null) => {
      pickedOnCanvas.current = id;
      select(id);
    },
    [select],
  );
}
