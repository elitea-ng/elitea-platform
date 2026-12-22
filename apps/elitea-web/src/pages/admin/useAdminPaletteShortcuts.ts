/**
 * What opens the admin command palette (issue 4202): Mod+K from anywhere, even
 * a text field (the chord types nothing, and `preventDefault` stops the
 * browser's own Ctrl+K omnibox or search-bar focus), and `/` when focus is not
 * in a field. The header button is the third way, in `./AdminNavSearchButton`.
 *
 * Mod+K is also CLAIMED from a desktop shell (`useSearchShortcut`), so a host
 * that binds the chord to its own palette hands it to this one.
 */
import { useEffect } from 'react';

import { useSearchShortcut } from '@/features/wiki-search';

import { isSlashOpen, isTypingTarget } from './adminPaletteKeys';

export function useAdminPaletteShortcuts(onOpen: () => void, enabled: boolean): void {
  useSearchShortcut(() => onOpen(), enabled);
  useEffect(() => {
    if (!enabled) return undefined;
    const onKey = (event: KeyboardEvent): void => {
      if (event.defaultPrevented || !isSlashOpen(event) || isTypingTarget(event.target)) return;
      event.preventDefault();
      onOpen();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [enabled, onOpen]);
}
