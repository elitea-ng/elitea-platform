/**
 * The toolkits / MCPs list's paging: `useListToolkitInstances` pages accumulated into one row list, over the server's own
 * search and type filter (issue 2910). Split out of `../Toolkits.tsx` to keep that page under the file-length and
 * complexity budgets.
 */
import { useCallback, useMemo, useState } from 'react';

import type { ToolkitInstance } from '@/shared/api/generated/model';
import { useListToolkitInstances } from '@/shared/api/generated/toolkits/toolkits';
import { unwrapListPage } from '@/shared/api/unwrap';

const PAGE_SIZE = 20;

/** The server's own bounds (`query` at most 128 characters, `type` at most 32 values): past them it answers 400. */
export const MAX_QUERY_LENGTH = 128;
export const MAX_TYPE_FILTERS = 32;

/** What the list asks the server to narrow to (issue 2910): the search text and the toolkit types. */
interface ListFilter {
  readonly query: string;
  readonly types: readonly string[];
}

/** The list request's parameters: the page, the list's kind, and the filter the server applies to the whole project. */
function listParams(page: number, isMCP: boolean, filter: ListFilter) {
  return {
    limit: PAGE_SIZE,
    offset: page * PAGE_SIZE,
    // The server filters by kind, so a page holds only this list's rows. Without it
    // the first 20 rows of a project with many toolkits held no MCP at all (#2092).
    mcp: isMCP,
    // The server filters by name or description and by exact type, and its `total` is the filtered one, so paging
    // reaches every match instead of only the rows already loaded.
    ...(filter.query === '' ? {} : { query: filter.query }),
    ...(filter.types.length === 0 ? {} : { type: [...filter.types] }),
  };
}

/** `resolvedPage === 0 ? freshRows : [...priorRows, ...freshRows]`, split out to keep {@link usePagedToolkitRows}'s own complexity under the §3.5 budget. */
function nextRowsAfterFetch(
  resolvedPage: number,
  priorRows: readonly ToolkitInstance[],
  freshRows: readonly ToolkitInstance[],
): readonly ToolkitInstance[] {
  return resolvedPage === 0 ? freshRows : [...priorRows, ...freshRows];
}

/** A DISABLED query (`enabled: projectId !== undefined`) reports `isLoading` `false` (TanStack Query: `isPending && isFetching`, never-started `isFetching` is `false`) — before `projectId` resolves off the router context, that misreads as "loaded, empty" rather than "hasn't started". Folds `projectId === undefined` in so every caller (spinner + the redirect gate below) gets the right signal. */
function derivePagedIsLoading(queryIsLoading: boolean, resolvedPage: number, projectId: string | undefined): boolean {
  if (projectId === undefined) return true;
  return queryIsLoading && resolvedPage === 0;
}

interface PageTotalsInput {
  readonly wire: { readonly total: number } | undefined;
  readonly resolvedPage: number;
  readonly isError: boolean;
  readonly isFetching: boolean;
  /** A new search or filter is loading over the previous results: their total stays until the new one arrives. */
  readonly isRefiltering: boolean;
  readonly lastTotal: number;
}

/** The list's total and whether more pages are held by the server. */
function pageTotals(input: PageTotalsInput): { totalCount: number; hasMoreRawPages: boolean; hasMore: boolean } {
  const { wire, resolvedPage, isError, isFetching, isRefiltering, lastTotal } = input;
  const totalCount = wire?.total ?? (isRefiltering ? lastTotal : 0);
  // `hasMore` hides "load more" while a fetch is in flight; the redirect gate must not inherit that,
  // or a refetch on re-entry reads as an empty project and sends the person to Create (#2000).
  // While a later page is in flight `wire` is undefined and `totalCount` reads 0: that is "not known yet",
  // never "no more rows", or the redirect gate sends the person to Create mid load-more (#2092).
  const nextPageUnknown = resolvedPage > 0 && wire === undefined && !isError;
  const hasMoreRawPages = nextPageUnknown || (resolvedPage + 1) * PAGE_SIZE < totalCount;
  return { totalCount, hasMoreRawPages, hasMore: !isFetching && hasMoreRawPages };
}

interface UsePagedToolkitRowsResult {
  readonly rows: readonly ToolkitInstance[];
  readonly isLoading: boolean;
  readonly isFetchingMore: boolean;
  readonly isError: boolean;
  readonly hasMore: boolean;
  /** Whether the server holds rows past the ones loaded, regardless of a fetch in flight. The redirect gate reads THIS, not `hasMore` (#2000). */
  readonly hasMoreRawPages: boolean;
  readonly totalCount: number;
  readonly onLoadMore: () => void;
  /** A new search or filter is loading and the previous results are still shown (issue 2910). */
  readonly isRefreshing: boolean;
}

/**
 * Real pagination/accumulation over `useListToolkitInstances` (`@/shared/
 * api/generated/toolkits/toolkits` — the SAME primitive `./lib/
 * useToolkitDetail.ts` already reaches for; `useLoadToolkits`/a `renderCard`
 * are budget-capped out of `features/toolkits`' public `index.ts` — see the
 * `Toolkits` doc comment below).
 *
 * `page`/`accumulatedRows` reset, and each new page's rows append, DURING
 * RENDER (React's "adjusting state when a prop changes" pattern:
 * https://react.dev/learn/you-might-not-need-an-effect#adjusting-some-state-when-a-prop-changes,
 * not a `useEffect`) so every returned value is consistent within ONE
 * render — an effect-based version raced `totalCount` (always current, read
 * off `query.data`) against a not-yet-committed `setAccumulatedRows`,
 * leaving `rows` empty for one extra render: long enough for the
 * private-empty-project auto-redirect below to misfire on a non-empty one.
 */
export function usePagedToolkitRows(projectId: string | undefined, isMCP: boolean, filter: ListFilter): UsePagedToolkitRowsResult {
  const safeProjectId = projectId ?? '';
  const [page, setPage] = useState(0);
  const [accumulatedRows, setAccumulatedRows] = useState<readonly ToolkitInstance[]>([]);

  // Another project or kind is a different list: rows start empty. A new search or type filter (issue 2910) starts over
  // from the first page too, but the previous results stay on screen until the new ones arrive.
  const scopeKey = `${safeProjectId}|${String(isMCP)}`;
  const filterKey = JSON.stringify([filter.query, filter.types]);
  const [prevScopeKey, setPrevScopeKey] = useState(scopeKey);
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey);
  const [refiltering, setRefiltering] = useState(false);
  const [lastTotal, setLastTotal] = useState(0);
  let resolvedPage = page;
  let resolvedRows = accumulatedRows;
  let isRefiltering = refiltering;
  if (scopeKey !== prevScopeKey) {
    setPrevScopeKey(scopeKey);
    setPrevFilterKey(filterKey);
    setPage(0);
    setAccumulatedRows([]);
    setRefiltering(false);
    resolvedPage = 0;
    resolvedRows = [];
    isRefiltering = false;
  } else if (filterKey !== prevFilterKey) {
    setPrevFilterKey(filterKey);
    setPage(0);
    setRefiltering(true);
    resolvedPage = 0;
    isRefiltering = true;
  }

  const query = useListToolkitInstances(
    safeProjectId,
    listParams(resolvedPage, isMCP, filter),
    { query: { enabled: projectId !== undefined } },
  );
  // R-A6 (#132) via the one helper. `undefined` is preserved deliberately:
  // the `wire !== prevWire` sentinel below distinguishes "no response yet"
  // from "a page arrived", and memoising keeps that identity stable per fetch
  // (an unmemoised fresh object would re-trigger it every render).
  const wire = useMemo(
    () => (query.data === undefined ? undefined : unwrapListPage<ToolkitInstance>(query.data, 'listToolkitInstances')),
    [query.data],
  );

  // Starts `undefined`, NOT `wire`: a remount that finds the page already in
  // the query cache (a second visit, or one right after a toolkit was created)
  // has `wire` on its first render, and seeding the sentinel with it meant the
  // rows were never accumulated: the list read empty and showed the "new
  // toolkit" view until a refetch happened to hand back a new object.
  const [prevWire, setPrevWire] = useState<typeof wire>(undefined);
  if (wire !== prevWire) {
    setPrevWire(wire);
    if (wire !== undefined) {
      resolvedRows = nextRowsAfterFetch(resolvedPage, resolvedRows, wire.rows);
      setAccumulatedRows(resolvedRows);
      setLastTotal(wire.total);
      setRefiltering(false);
      isRefiltering = false;
    }
  }

  // Settled: this key's rows are in and nothing is fetching (a revert to a cached filter gets no new response).
  isRefiltering = isRefiltering && !query.isError && (query.isFetching || query.data === undefined);
  const { totalCount, hasMoreRawPages, hasMore } = pageTotals({ wire, resolvedPage, isError: query.isError, isFetching: query.isFetching, isRefiltering, lastTotal });
  const onLoadMore = useCallback(() => setPage((prev) => prev + 1), []);

  return {
    rows: resolvedRows,
    isLoading: derivePagedIsLoading(query.isLoading && !isRefiltering, resolvedPage, projectId),
    isRefreshing: isRefiltering,
    isFetchingMore: query.isFetching && resolvedPage > 0,
    isError: query.isError,
    hasMore,
    hasMoreRawPages,
    totalCount,
    onLoadMore,
  };
}
