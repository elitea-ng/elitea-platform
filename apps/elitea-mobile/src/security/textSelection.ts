import { createContext, useContext } from 'react';

import { useShareOut } from '@/security/policy';

/**
 * True inside a part of the screen that opens its own menu on a long press (a message with its
 * actions). Text in it is not selectable: the system's Copy menu would open on top of that menu.
 */
export const OwnLongPressMenu = createContext(false);

/** May text here be selected in place: the workspace allows sharing out, and a long press has no menu of its own. */
export function useTextSelectable(): boolean {
  const shareOut = useShareOut();
  const ownMenu = useContext(OwnLongPressMenu);
  return shareOut && !ownMenu;
}
