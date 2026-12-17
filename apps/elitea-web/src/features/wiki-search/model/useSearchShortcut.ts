/**
 * ⌘K (Ctrl+K off macOS) opens the wiki search from anywhere on the DeepWiki
 * page (issue 3988), even from a field: the chord types nothing.
 *
 * TWO PATHS, ONE OUTCOME. In a browser tab nothing else binds the chord, and
 * a window listener takes it. In the desktop app the shell binds it to its
 * command palette, so the page also CLAIMS it (`shared/lib/shortcutClaims`):
 * the shell hands ⌘K — as a key or as its host menu's command — to the claim
 * and keeps its palette shut. Whichever listener runs first, the key is
 * handled once: each path skips a key the other already took
 * (`defaultPrevented`). Released on unmount: the shell has ⌘K back.
 */
import { useEffect, useRef } from 'react';

import { claimShortcut } from '@/shared/lib/shortcutClaims';

/** Whether a key event is the search chord. */
export function isSearchChord(event: Pick<KeyboardEvent, 'key' | 'metaKey' | 'ctrlKey' | 'altKey' | 'shiftKey'>): boolean {
  return (event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === 'k';
}

/** `onOpen` gets the key event, or null when the chord came from the desktop host's menu. */
export function useSearchShortcut(onOpen: (event: KeyboardEvent | null) => void, enabled: boolean): void {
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
    const release = claimShortcut('mod+k', (event) => {
      latest.current(event);
    });
    return () => {
      window.removeEventListener('keydown', onKey);
      release();
    };
  }, [enabled]);
}
