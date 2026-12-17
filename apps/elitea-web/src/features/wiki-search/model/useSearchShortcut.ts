/**
 * ⌘K (Ctrl+K off macOS) opens the wiki search from anywhere on the DeepWiki
 * page (issue 3988), even from a field: the chord types nothing. A key some
 * other handler already took (`defaultPrevented`) is left to it.
 */
import { useEffect, useRef } from 'react';

/** Whether a key event is the search chord. */
export function isSearchChord(event: Pick<KeyboardEvent, 'key' | 'metaKey' | 'ctrlKey' | 'altKey' | 'shiftKey'>): boolean {
  return (event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === 'k';
}

export function useSearchShortcut(onOpen: (event: KeyboardEvent) => void, enabled: boolean): void {
  const latest = useRef(onOpen);
  latest.current = onOpen;
  useEffect(() => {
    if (!enabled) return undefined;
    const onKey = (event: KeyboardEvent) => {
      if (event.defaultPrevented || !isSearchChord(event)) return;
      event.preventDefault();
      latest.current(event);
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
    };
  }, [enabled]);
}
