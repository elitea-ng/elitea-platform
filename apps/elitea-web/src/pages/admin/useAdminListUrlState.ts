/**
 * The state of a paged, filtered admin list, mirrored into the address.
 *
 * A reload, a link sent to a colleague and Back from a page the list opened all
 * land on the same page of the same filter. The address is written with
 * `replaceState` (never `pushState`: a filter change is not a place to go Back
 * to, and each would otherwise add a history entry) and every parameter this
 * hook does not own is kept. A value that equals its default is left out, so a
 * list that has not been touched has a clean address.
 *
 * Changing any filter, or the page size, returns to the first page: the offset
 * of a page that no longer exists would show an empty list that looks like "no
 * results".
 *
 * The router owns the same address. It writes a search value that reads as JSON
 * in quotes, so a value is read back without them, and Back between two
 * searches of one page changes the address without remounting the page, so the
 * state is read again on `popstate`.
 */
import { useCallback, useEffect, useState } from 'react';

import { ADMIN_PAGE_SIZES } from './AdminPager';
import { unquoted } from './adminDeepLink';

/** One text or toggle filter of a list. */
export type AdminListFilterValue = string | boolean;

export interface AdminListUrlState<F extends Readonly<Record<string, AdminListFilterValue>>> {
  readonly filters: F;
  readonly offset: number;
  readonly pageSize: number;
  /** Sets one filter and returns to the first page. */
  readonly setFilter: <K extends keyof F>(key: K, value: F[K]) => void;
  /** Replaces every filter and returns to the first page. */
  readonly setFilters: (filters: F) => void;
  readonly setOffset: (offset: number) => void;
  /** Sets the page size and returns to the first page. */
  readonly setPageSize: (pageSize: number) => void;
}

const OFFSET_PARAM = 'offset';
const SIZE_PARAM = 'size';

function readInt(params: URLSearchParams, key: string): number | undefined {
  const raw = params.get(key);
  if (raw === null || !/^\d{1,9}$/u.test(raw)) return undefined;
  return Number(raw);
}

/**
 * The values a filter with a closed set may take. An address that names another
 * one (an old link, a typed one) reads as the default: the server would refuse
 * it and its select could not show it.
 */
export type AdminListAllowed<F> = { readonly [K in keyof F]?: readonly string[] };

function readFilter(raw: string | null, fallback: AdminListFilterValue, allowed: readonly string[] | undefined): AdminListFilterValue {
  if (raw === null) return fallback;
  if (typeof fallback === 'boolean') return raw === 'true';
  const value = unquoted(raw).slice(0, 128);
  return allowed === undefined || allowed.includes(value) ? value : fallback;
}

function readAddress<F extends Readonly<Record<string, AdminListFilterValue>>>(
  defaults: F,
  defaultPageSize: number,
  allowed: AdminListAllowed<F> | undefined,
): { filters: F; offset: number; pageSize: number } {
  const params = typeof window === 'undefined' ? new URLSearchParams() : new URLSearchParams(window.location.search);
  const filters: Record<string, AdminListFilterValue> = {};
  for (const [key, fallback] of Object.entries(defaults)) {
    filters[key] = readFilter(params.get(key), fallback, allowed?.[key]);
  }
  const size = readInt(params, SIZE_PARAM);
  return {
    filters: filters as F,
    offset: readInt(params, OFFSET_PARAM) ?? 0,
    pageSize: size !== undefined && ADMIN_PAGE_SIZES.includes(size) ? size : defaultPageSize,
  };
}

function writeAddress(
  defaults: Readonly<Record<string, AdminListFilterValue>>,
  defaultPageSize: number,
  state: { filters: Readonly<Record<string, AdminListFilterValue>>; offset: number; pageSize: number },
): void {
  if (typeof window === 'undefined') return;
  const params = new URLSearchParams(window.location.search);
  const put = (key: string, value: string | undefined): void => {
    if (value === undefined) params.delete(key);
    else params.set(key, value);
  };
  for (const [key, value] of Object.entries(state.filters)) {
    const isDefault = value === defaults[key];
    put(key, isDefault ? undefined : String(value));
  }
  put(OFFSET_PARAM, state.offset === 0 ? undefined : String(state.offset));
  put(SIZE_PARAM, state.pageSize === defaultPageSize ? undefined : String(state.pageSize));
  const query = params.toString();
  if (query === window.location.search.replace(/^\?/u, '')) return;
  window.history.replaceState(
    window.history.state,
    '',
    `${window.location.pathname}${query === '' ? '' : `?${query}`}${window.location.hash}`,
  );
}

/**
 * `defaults` names the filters and their empty values (`''` for text, `false`
 * for a toggle); their keys are the address parameters. `defaults` and `allowed`
 * must be constants of the module, not literals of the render.
 */
export function useAdminListUrlState<F extends Readonly<Record<string, AdminListFilterValue>>>(
  defaults: F,
  defaultPageSize: number,
  allowed?: AdminListAllowed<F>,
): AdminListUrlState<F> {
  const [state, setState] = useState(() => readAddress(defaults, defaultPageSize, allowed));

  useEffect(() => {
    const onPopState = (): void => setState(readAddress(defaults, defaultPageSize, allowed));
    window.addEventListener('popstate', onPopState);
    return () => window.removeEventListener('popstate', onPopState);
  }, [defaults, defaultPageSize, allowed]);

  useEffect(() => writeAddress(defaults, defaultPageSize, state), [defaults, defaultPageSize, state]);

  const setFilter = useCallback(
    <K extends keyof F>(key: K, value: F[K]) =>
      setState((current) => ({ ...current, filters: { ...current.filters, [key]: value }, offset: 0 })),
    [],
  );
  const setFilters = useCallback((filters: F) => setState((current) => ({ ...current, filters, offset: 0 })), []);
  const setOffset = useCallback((offset: number) => setState((current) => ({ ...current, offset })), []);
  const setPageSize = useCallback(
    (pageSize: number) => setState((current) => ({ ...current, pageSize, offset: 0 })),
    [],
  );

  return { ...state, setFilter, setFilters, setOffset, setPageSize };
}

/**
 * Moves to the last page that exists when the page the list is on has no rows
 * (rows went away while the reader was on a later page, or a link named an
 * offset past the end). Without it that page reads as "no results" for a list
 * that is not empty. A total of zero there goes to the first page: the list may
 * be empty, but a count taken from the page's own rows (the background jobs) is
 * also zero past the end. `loaded` is false while no answer is in, and for an
 * answer that is a failure rather than a page.
 */
export function useClampOffset(
  loaded: boolean,
  { offset, pageSize, shown, total }: { offset: number; pageSize: number; shown: number; total: number },
  setOffset: (offset: number) => void,
): void {
  useEffect(() => {
    if (!loaded || shown > 0 || offset === 0) return;
    setOffset(total === 0 ? 0 : Math.floor((total - 1) / pageSize) * pageSize);
  }, [loaded, shown, offset, total, pageSize, setOffset]);
}
