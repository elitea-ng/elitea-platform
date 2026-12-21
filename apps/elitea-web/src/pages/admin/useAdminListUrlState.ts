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
 */
import { useCallback, useEffect, useState } from 'react';

import { ADMIN_PAGE_SIZES } from './AdminPager';

/** One text or toggle filter of a list. */
export type AdminListFilterValue = string | boolean;

export interface AdminListUrlState<F extends Readonly<Record<string, AdminListFilterValue>>> {
  readonly filters: F;
  readonly offset: number;
  readonly pageSize: number;
  /** Sets one filter and returns to the first page. */
  readonly setFilter: <K extends keyof F>(key: K, value: F[K]) => void;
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

function readAddress<F extends Readonly<Record<string, AdminListFilterValue>>>(
  defaults: F,
  defaultPageSize: number,
): { filters: F; offset: number; pageSize: number } {
  const params = typeof window === 'undefined' ? new URLSearchParams() : new URLSearchParams(window.location.search);
  const filters: Record<string, AdminListFilterValue> = {};
  for (const [key, fallback] of Object.entries(defaults)) {
    const raw = params.get(key);
    if (raw === null) filters[key] = fallback;
    else filters[key] = typeof fallback === 'boolean' ? raw === 'true' : raw.slice(0, 128);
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
  window.history.replaceState(
    window.history.state,
    '',
    `${window.location.pathname}${query === '' ? '' : `?${query}`}${window.location.hash}`,
  );
}

/**
 * `defaults` names the filters and their empty values (`''` for text, `false`
 * for a toggle); their keys are the address parameters.
 */
export function useAdminListUrlState<F extends Readonly<Record<string, AdminListFilterValue>>>(
  defaults: F,
  defaultPageSize: number,
): AdminListUrlState<F> {
  const [state, setState] = useState(() => readAddress(defaults, defaultPageSize));

  useEffect(() => writeAddress(defaults, defaultPageSize, state), [defaults, defaultPageSize, state]);

  const setFilter = useCallback(
    <K extends keyof F>(key: K, value: F[K]) =>
      setState((current) => ({ ...current, filters: { ...current.filters, [key]: value }, offset: 0 })),
    [],
  );
  const setOffset = useCallback((offset: number) => setState((current) => ({ ...current, offset })), []);
  const setPageSize = useCallback(
    (pageSize: number) => setState((current) => ({ ...current, pageSize, offset: 0 })),
    [],
  );

  return { ...state, setFilter, setOffset, setPageSize };
}

/**
 * Moves to the last page that exists when the page the list is on has no rows
 * but the list still has some (rows went away while the reader was on a later
 * page, or a link named an offset past the end). Without it that page reads as
 * "no results" for a list that is not empty. `loaded` is false while the first
 * answer is pending.
 */
export function useClampOffset(
  loaded: boolean,
  { offset, pageSize, shown, total }: { offset: number; pageSize: number; shown: number; total: number },
  setOffset: (offset: number) => void,
): void {
  useEffect(() => {
    if (!loaded || shown > 0 || offset === 0 || total === 0) return;
    setOffset(Math.floor((total - 1) / pageSize) * pageSize);
  }, [loaded, shown, offset, total, pageSize, setOffset]);
}
