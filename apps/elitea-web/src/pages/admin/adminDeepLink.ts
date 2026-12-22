/**
 * A page opened by the command palette with something to show (issue 4202): the
 * query to put in its search box (`?q=`), or the section to open (`#section`).
 *
 * Two ways in, one outcome. A page that MOUNTS reads the address (a reload, a
 * link opened in a new tab, a palette hit on another page). A page that is
 * ALREADY open does not remount when the router changes only its search, so
 * the palette also announces the link on `window` after it navigates, and the
 * page applies the same payload. Applying twice is harmless: both set state to
 * the same value.
 */
import { useEffect, useRef } from 'react';

const DEEP_LINK_EVENT = 'admin-palette-link';

export interface AdminDeepLink {
  /** The search text to prefill; `''` for none. */
  readonly q: string;
  /** The section to open, without the `#`; `''` for none. */
  readonly hash: string;
}

/**
 * The router writes a search value that reads as JSON (`2024`, `true`) wrapped
 * in double quotes, so a project named 2024 must not prefill as `"2024"`.
 */
export function unquoted(value: string): string {
  if (value.length < 2 || !value.startsWith('"') || !value.endsWith('"')) return value;
  try {
    const parsed: unknown = JSON.parse(value);
    return typeof parsed === 'string' ? parsed : value;
  } catch {
    return value;
  }
}

/** The deep link in the current address. */
export function readAdminDeepLink(): AdminDeepLink {
  if (typeof window === 'undefined') return { q: '', hash: '' };
  const q = unquoted(new URLSearchParams(window.location.search).get('q') ?? '');
  return { q, hash: window.location.hash.replace(/^#/u, '') };
}

/** Tells the open page about a link the palette just navigated to. */
export function announceAdminDeepLink(link: AdminDeepLink): void {
  window.dispatchEvent(new CustomEvent<AdminDeepLink>(DEEP_LINK_EVENT, { detail: link }));
}

/**
 * Applies the deep link of the address when the page mounts, and each one the
 * palette announces while it is open. `apply` is called only for a link that
 * carries something.
 *
 * `onMount: false` is for a page that reads its own state from the address
 * (`./useAdminListUrlState`): applying the address again on mount would undo
 * part of it, such as the page number beside the search.
 */
export function useAdminDeepLink(
  apply: (link: AdminDeepLink) => void,
  { onMount = true }: { readonly onMount?: boolean } = {},
): void {
  const latest = useRef(apply);
  latest.current = apply;
  useEffect(() => {
    const run = (link: AdminDeepLink): void => {
      if (link.q !== '' || link.hash !== '') latest.current(link);
    };
    if (onMount) run(readAdminDeepLink());
    const onLink = (event: Event): void => run((event as CustomEvent<AdminDeepLink>).detail);
    window.addEventListener(DEEP_LINK_EVENT, onLink);
    return () => window.removeEventListener(DEEP_LINK_EVENT, onLink);
  }, [onMount]);
}
