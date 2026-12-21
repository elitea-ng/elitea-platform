/**
 * The palette's keyboard (issue 4202), as a pure function of the key, the rows
 * and the highlighted row, so it is tested without a DOM.
 *
 * Up and Down move through the rows and wrap; Enter opens the highlighted row,
 * Cmd or Ctrl with Enter opens it in a new tab; Tab and Shift+Tab move to the
 * first row of the next or previous group. Esc is the dialog's own.
 */
export interface PaletteKey {
  readonly key: string;
  readonly metaKey: boolean;
  readonly ctrlKey: boolean;
  readonly shiftKey: boolean;
  readonly isComposing: boolean;
}

export type PaletteKeyAction =
  | { readonly type: 'move'; readonly index: number }
  | { readonly type: 'open'; readonly index: number; readonly newTab: boolean }
  | null;

/** The index of the first row of each group, in order. */
export type GroupStarts = readonly number[];

function groupStep(starts: GroupStarts, active: number, backwards: boolean): number {
  if (starts.length === 0) return active;
  // The group the active row is in: the last start at or before it.
  const current = starts.reduce((found, start, index) => (start <= active ? index : found), 0);
  const next = (current + (backwards ? -1 : 1) + starts.length) % starts.length;
  return starts[next] ?? active;
}

export function paletteKeyAction(event: PaletteKey, count: number, active: number, starts: GroupStarts): PaletteKeyAction {
  // 'Process' is the key an IME reports while it holds the keystroke.
  if (count === 0 || event.isComposing || event.key === 'Process') return null;
  switch (event.key) {
    case 'ArrowDown':
      return { type: 'move', index: (active + 1) % count };
    case 'ArrowUp':
      return { type: 'move', index: (active - 1 + count) % count };
    case 'Tab':
      // One group: Tab keeps its normal job, leaving the field for the dialog's controls.
      if (starts.length <= 1) return null;
      return { type: 'move', index: groupStep(starts, active, event.shiftKey) };
    case 'Enter':
      return { type: 'open', index: active, newTab: event.metaKey || event.ctrlKey };
    default:
      return null;
  }
}

/** Whether a key opens the palette from outside a field: `/` with no modifier. */
export function isSlashOpen(event: Pick<KeyboardEvent, 'key' | 'metaKey' | 'ctrlKey' | 'altKey'>): boolean {
  return event.key === '/' && !event.metaKey && !event.ctrlKey && !event.altKey;
}

/** Whether a key event's target is somewhere the user types. */
export function isTypingTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  const tag = target.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
}
