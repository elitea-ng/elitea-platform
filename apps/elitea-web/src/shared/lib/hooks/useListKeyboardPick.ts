import { useEffect, useRef, useState } from 'react';
import type { RefObject } from 'react';

export interface UseListKeyboardPickParams {
  /** One stable key per row, in the order shown. */
  readonly keys: readonly string[];
  /** What the rows answer (the typed query). A new value moves the highlight back to the first row. */
  readonly query: string;
  readonly onPick: (index: number) => void;
  /** The rows for this query are still loading: Enter must not reach the composer, which would send the typed name. */
  readonly holdEnter?: boolean | undefined;
}

export interface UseListKeyboardPickResult {
  /** The row Enter picks, or -1 when there is none. */
  readonly activeIndex: number;
  /** The scrolling container: the active row (`data-active="true"`) is kept in view inside it. */
  readonly listRef: RefObject<HTMLDivElement | null>;
}

/** ARIA of the element whose children are the rows. The focus stays in the message box, so no native `<select>` can serve. */
export function pickListProps(label: string) {
  return { role: 'listbox', 'aria-label': label } as const;
}

/** ARIA of one row, and the mark by which the active one is kept in view. */
export function pickRowProps(isActive: boolean) {
  return { role: 'option', 'aria-selected': isActive, 'data-active': isActive } as const;
}

/**
 * Keyboard use of a list that opens above the message box while the caret
 * stays in the text (the "#" and "@" lists, issue 3931): the first row is
 * active, the arrows move it, and Enter picks it.
 *
 * It listens on `document` in the capture phase, so a picking Enter never
 * reaches the composer, which would send the text. With no rows, Enter is left
 * alone and sends as usual. An Enter that ends an IME composition is not a pick.
 */
export function useListKeyboardPick({ keys, query, onPick, holdEnter = false }: UseListKeyboardPickParams): UseListKeyboardPickResult {
  const listRef = useRef<HTMLDivElement>(null);
  // Remembered by key, not by index: the rows are often rebuilt on a render that changes nothing on screen.
  const [moved, setMoved] = useState<{ readonly query: string; readonly key: string | undefined }>();
  const movedIndex = moved?.query === query && moved.key !== undefined ? keys.indexOf(moved.key) : -1;
  const activeIndex = keys.length === 0 ? -1 : Math.max(movedIndex, 0);

  useEffect(() => {
    if (keys.length === 0 && !holdEnter) return;

    const move = (event: KeyboardEvent, step: number): void => {
      event.preventDefault();
      setMoved({ query, key: keys[(activeIndex + step + keys.length) % keys.length] });
    };
    const handleKeyDown = (event: KeyboardEvent): void => {
      if (event.isComposing) return;
      if (event.key === 'Enter') {
        // While the rows load only the sending Enter waits: Shift+Enter and Ctrl+Enter still start a new line.
        if (activeIndex < 0 && (event.shiftKey || event.ctrlKey || event.metaKey)) return;
        event.preventDefault();
        event.stopPropagation();
        if (activeIndex >= 0) onPick(activeIndex);
        return;
      }
      if (activeIndex < 0) return;
      if (event.key === 'ArrowDown') move(event, 1);
      if (event.key === 'ArrowUp') move(event, -1);
    };

    document.addEventListener('keydown', handleKeyDown, true);
    return () => document.removeEventListener('keydown', handleKeyDown, true);
  }, [keys, query, activeIndex, onPick, holdEnter]);

  const activeKey = keys[activeIndex];
  useEffect(() => {
    const list = listRef.current;
    const row = list?.querySelector('[data-active="true"]');
    if (!list || !row) return;
    const box = list.getBoundingClientRect();
    const rowBox = row.getBoundingClientRect();
    if (rowBox.top < box.top) list.scrollTop -= box.top - rowBox.top;
    else if (rowBox.bottom > box.bottom) list.scrollTop += rowBox.bottom - box.bottom;
  }, [activeKey]);

  return { activeIndex, listRef };
}
