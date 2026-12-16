/**
 * Whether a key event comes from somewhere the user types: an input, a text
 * area, a select or editable content (CodeMirror is one). The wiki's page-wide
 * keys (`/`, `[`, `]`) are letters there and must stay letters.
 */
export function isTypingTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  return ['INPUT', 'TEXTAREA', 'SELECT'].includes(target.tagName);
}
