/**
 * Esc Esc: two presses of Escape within {@link DOUBLE_ESCAPE_MS} call `onDouble` (Chat and a Local work thread stop
 * the running turn with it). A single press does nothing here.
 *
 * Escape belongs to whatever is open first. A press that something handled (`defaultPrevented`: the composer's "/",
 * "@", "#" and "~" lists) or that reaches the page while a menu, a dialog or a list box is open does not count, and
 * starts the pair again: the press that closed a menu is never the first of a pair. MUI's menus and dialogs stop
 * Escape before it reaches the window, so the press that closes one is not seen at all.
 *
 * Only a popup the person can see counts as open (issue 3555): one left in the page while closed (hidden, `aria-hidden`,
 * `inert` or not displayed) is not, or it would turn the shortcut off for as long as it stays mounted.
 *
 * Listens on the window only while `active` (a turn runs), so focus may be anywhere on the page.
 */
import { useEffect, useRef } from 'react';

export const DOUBLE_ESCAPE_MS = 500;

/** Something open owns Escape: a menu, a modal dialog, a list box (a picker, an autocomplete). */
const OPEN_POPUP = '[role="menu"], [role="listbox"], [role="dialog"][aria-modal="true"]';

/** The element and every ancestor are shown: not `hidden`, `aria-hidden`, `inert`, `display: none` or `visibility: hidden`. */
function shown(element: Element): boolean {
  for (let node: Element | null = element; node !== null; node = node.parentElement) {
    if (node.hasAttribute('hidden') || node.getAttribute('aria-hidden') === 'true' || node.hasAttribute('inert')) return false;
    const style = window.getComputedStyle(node);
    if (style.display === 'none' || style.visibility === 'hidden') return false;
  }
  return true;
}

/** A popup the person can see is open. */
function hasOpenPopup(root: ParentNode = document): boolean {
  return Array.from(root.querySelectorAll(OPEN_POPUP)).some(shown);
}

export function useDoubleEscape(active: boolean, onDouble: () => void): void {
  const latest = useRef(onDouble);
  useEffect(() => {
    latest.current = onDouble;
  });
  useEffect(() => {
    if (!active) return undefined;
    let first: number | null = null;
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key !== 'Escape' || event.repeat || event.isComposing) return;
      if (event.defaultPrevented || hasOpenPopup()) {
        first = null;
        return;
      }
      const now = Date.now();
      if (first !== null && now - first <= DOUBLE_ESCAPE_MS) {
        first = null;
        latest.current();
        return;
      }
      first = now;
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [active]);
}
