/**
 * The palette's outside keys (issue 4202). The keys inside the search field
 * (arrows, Enter, Escape) belong to the combobox: `./useAdminPaletteCombobox`.
 */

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
