/**
 * The "~" skill list's keys while it is open: arrows move the highlight, Enter
 * picks the highlighted skill, Escape closes the list. Each key it handles is
 * marked handled, so the composer does not also act on it, and the Escape that
 * closes the list is never the first of an Esc Esc stop (`useDoubleEscape`,
 * issue 3555). Split out of `useChatSkillMention` for its file budget.
 */

export interface SkillListKeyActions<T> {
  readonly items: readonly T[];
  readonly highlightedIndex: number;
  readonly setHighlightedIndex: (update: (prev: number) => number) => void;
  readonly onSelect: (item: T) => void;
  readonly onClose: () => void;
}

export function handleSkillListKey<T>(event: { readonly key: string; preventDefault: () => void }, actions: SkillListKeyActions<T>): void {
  const { items, highlightedIndex, setHighlightedIndex, onSelect, onClose } = actions;
  const { key } = event;
  // Escape first: the list is open even when nothing matches the query, and closing it must still not arm a stop.
  if (key === 'Escape') {
    event.preventDefault();
    onClose();
    return;
  }
  if (items.length === 0) return;
  if (key === 'ArrowDown') {
    event.preventDefault();
    setHighlightedIndex((prev) => (prev + 1) % items.length);
  } else if (key === 'ArrowUp') {
    event.preventDefault();
    setHighlightedIndex((prev) => (prev <= 0 ? items.length - 1 : prev - 1));
  } else if (key === 'Enter') {
    event.preventDefault();
    const item = items[highlightedIndex];
    if (item !== undefined) onSelect(item);
  }
}
