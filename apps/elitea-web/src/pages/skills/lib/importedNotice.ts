import { useEffect, useState } from 'react';

/**
 * The sentence an import leaves for the page it opens (#4508): the toast says
 * the real name or saved version, but the person lands on the skill's own page,
 * which is another route. The Skills page leaves the sentence here just before
 * it navigates; the skill page shows it once and clears it.
 */
let waiting: string | undefined;

export function leaveImportNotice(message: string): void {
  waiting = message;
}

/** The sentence left for this page, once; `onClose` clears it. */
export function useImportNotice(): { readonly message: string | undefined; readonly onClose: () => void } {
  const [message, setMessage] = useState(waiting);
  useEffect(() => {
    // Cleared after the first read, so a reload or a later visit shows nothing.
    waiting = undefined;
  }, []);
  return { message, onClose: () => setMessage(undefined) };
}
