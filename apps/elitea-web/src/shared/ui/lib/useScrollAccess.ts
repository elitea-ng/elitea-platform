import { useCallback, useEffect, useRef, useState } from 'react';

const FOCUSABLE =
  'a[href], button, input, select, textarea, summary, [tabindex]:not([tabindex="-1"]), [contenteditable="true"]';

export interface ScrollAccess {
  readonly ref: (element: HTMLElement | null) => void;
  /** Spread onto the scroll area: a tab stop and a name, only while they are needed. */
  readonly props: { readonly tabIndex?: 0; readonly 'aria-label'?: string; readonly role?: 'region' };
}

/** Whether an element scrolls and holds nothing a keyboard can reach: it then needs a stop of its own. */
export function needsScrollStop(element: HTMLElement): boolean {
  const scrolls = element.scrollHeight > element.clientHeight + 1 || element.scrollWidth > element.clientWidth + 1;
  return scrolls && element.querySelector(FOCUSABLE) === null;
}

/**
 * A scroll area must be reachable by keyboard (axe `scrollable-region-focusable`).
 * When it scrolls and has nothing focusable inside, it gets `tabIndex` 0 and
 * the given name (and a region role when `asRegion`, for an element with no role of its own), so the arrow keys scroll it; when it does not
 * scroll, or holds a focusable thing, it gets no extra tab stop.
 */
export function useScrollAccess(label: string | undefined, asRegion = false): ScrollAccess {
  const [needed, setNeeded] = useState(false);
  const element = useRef<HTMLElement | null>(null);
  const check = useCallback(() => {
    if (element.current !== null) setNeeded(needsScrollStop(element.current));
  }, []);
  const ref = useCallback(
    (next: HTMLElement | null) => {
      element.current = next;
      check();
    },
    [check],
  );
  useEffect(() => {
    const current = element.current;
    if (current === null) return;
    check();
    const resize = new ResizeObserver(check);
    resize.observe(current);
    const mutation = new MutationObserver(check);
    mutation.observe(current, { childList: true, subtree: true });
    return () => {
      resize.disconnect();
      mutation.disconnect();
    };
  }, [check]);
  return {
    ref,
    props: needed ? { tabIndex: 0, ...(asRegion ? { role: 'region' as const } : {}), 'aria-label': label ?? '' } : {},
  };
}
