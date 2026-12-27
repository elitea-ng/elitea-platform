import { useCallback, useState } from 'react';

/** What a keyboard can reach: a disabled control and a hidden input cannot be. */
const FOCUSABLE = [
  'a[href]',
  'button:not(:disabled)',
  'input:not(:disabled):not([type="hidden"])',
  'select:not(:disabled)',
  'textarea:not(:disabled)',
  'summary',
  '[tabindex]:not([tabindex="-1"])',
  '[contenteditable="true"]',
].join(', ');

export interface ScrollAccess {
  readonly ref: (element: HTMLElement | null) => (() => void) | undefined;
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
 * When it scrolls and has nothing a keyboard can reach inside, it gets `tabIndex`
 * 0 and the given name when there is one (and a region role when `asRegion`, for an element with
 * no role of its own); otherwise it gets no extra tab stop. The observers live
 * and die with the element through the ref, so an area that mounts later or is
 * replaced is watched too.
 */
export function useScrollAccess(label: string | undefined, asRegion = false): ScrollAccess {
  const [needed, setNeeded] = useState(false);
  const ref = useCallback((element: HTMLElement | null) => {
    if (element === null) return undefined;
    const check = (): void => setNeeded(needsScrollStop(element));
    check();
    const resize = new ResizeObserver(check);
    resize.observe(element);
    const mutation = new MutationObserver(check);
    mutation.observe(element, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ['disabled', 'tabindex', 'href'],
    });
    return () => {
      resize.disconnect();
      mutation.disconnect();
    };
  }, []);
  return {
    ref,
    props: needed
      ? {
          tabIndex: 0,
          ...(asRegion ? { role: 'region' as const } : {}),
          ...(label === undefined || label === '' ? {} : { 'aria-label': label }),
        }
      : {},
  };
}
