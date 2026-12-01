/**
 * How much of a long thread is mounted. A turn that runs for hours makes
 * thousands of tool rows, and a thread many such turns; with all of them in
 * the document the desktop's web view spent its time compositing them, grew
 * past 2 GB and stopped painting (the window showed through). So the
 * transcript mounts its end, and the rest on request ("Show earlier …").
 *
 * The cut moves only while the reader follows the newest line
 * (`TranscriptFollowContext`): rows never vanish from above someone reading,
 * and what they asked to see is dropped again once they are back at the end.
 */
import { createContext, useCallback, useContext, useState } from 'react';

/** The reader is at the newest line (`useStickToBottom`). */
export const TranscriptFollowContext = createContext(true);

/** Where the mounted tail starts: at least `size` entries stay, cut a whole `chunk` at a time so it rarely moves. */
export function tailStart(length: number, size: number, chunk: number): number {
  return length <= size + chunk ? 0 : Math.floor((length - size) / chunk) * chunk;
}

export function useTail(length: number, size: number, chunk: number): { start: number; showEarlier: () => void } {
  const following = useContext(TranscriptFollowContext);
  /** How many more entries the reader asked for. */
  const [extra, setExtra] = useState(0);
  /** The start kept while the reader is away from the end; `null` while following. */
  const [held, setHeld] = useState<number | null>(null);
  const live = tailStart(length, size + extra, chunk);
  if (following && held !== null) {
    setHeld(null);
    setExtra(0);
  }
  if (!following && held === null) setHeld(live);
  const start = following ? live : Math.min(held ?? live, live);
  const showEarlier = useCallback(() => {
    setExtra((value) => value + chunk);
    setHeld((value) => (value === null ? null : Math.max(0, Math.min(value, start) - chunk)));
  }, [chunk, start]);
  return { start, showEarlier };
}
