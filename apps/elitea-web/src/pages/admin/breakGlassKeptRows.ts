/**
 * The break-glass requests a page has shown, kept while it stays open.
 *
 * An answer re-reads the queue, and the request it answered leaves the queue.
 * When the card of that request unmounted with it, the person lost the
 * "Approved" confirmation, or the refusal of an answer that came too late
 * (`elevation_request_decided`, `elevation_request_expired`), at the moment
 * it was due. So a row stays where it was shown, marked `gone` once the list
 * no longer holds it, and its card says why it takes no answer.
 */
import { useState } from 'react';

import type { Elevation } from '@/shared/api/generated/model';

export interface KeptRow {
  readonly row: Elevation;
  /** The caller's own request: it can be read, never answered. */
  readonly own: boolean;
  /** The list no longer holds it: somebody answered it, or it expired. */
  readonly gone: boolean;
}

/** `rows`, plus the rows shown before that left them, in the order first shown. */
export function useKeptRows(rows: readonly Omit<KeptRow, 'gone'>[]): KeptRow[] {
  const [kept, setKept] = useState<readonly Omit<KeptRow, 'gone'>[]>(rows);
  const added = rows.filter((entry) => !kept.some((seen) => seen.row.id === entry.row.id));
  // Derived state, set while rendering: the next render holds the new rows.
  if (added.length > 0) setKept([...kept, ...added]);
  const latest = new Map(rows.map((entry) => [entry.row.id, entry]));
  return [...kept, ...added].map((seen) => {
    const current = latest.get(seen.row.id);
    return current === undefined ? { ...seen, gone: true } : { ...current, gone: false };
  });
}
