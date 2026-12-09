/**
 * Paging of the Audit Trail tables, shared by the page and the activity
 * drawers (ADR-0058 E11.6b, issue 2714).
 *
 * The span list sorted by time pages by keyset: each page that more rows
 * follow carries a `next_cursor`, and the next page is read AFTER that row
 * rather than at an
 * offset, so rows written while the operator pages neither repeat nor push a
 * row off a page. The cursor of each page is remembered when the operator
 * moves forward to it, so "Previous" goes back to the same rows. The
 * remembered cursors belong to one set of filters, sort and page size: any
 * change of those starts with none, so a cursor is never sent under other
 * filters.
 *
 * The span list counts at most 10 000 rows: past that the footer reads
 * "more than 10 000" and "Next" follows the rows, not the count: by time,
 * the server's next cursor (it reads one row past the page, so a page that
 * ends on the last row has none); by another column, a full page.
 */
import { useCallback, useState } from 'react';

import { t } from '@/shared/i18n';

import type { AuditSpanPageView, AuditViewMode } from './api/adminAuditApi';

/** The sort the span list pages by keyset; any other sort pages by offset. */
const KEYSET_SORT = 'timestamp';

interface AuditCursorPaging {
  /** The cursor that reads the current page, when one is known. */
  readonly cursor: string | undefined;
  /** Move to `next`, remembering the cursor that reads it when moving forward. */
  readonly goTo: (next: number, nextCursor: string | null | undefined) => void;
}

/** The cursors remembered under one set of filters, sort and page size. */
interface RememberedCursors {
  readonly scope: string;
  readonly byPage: Readonly<Record<number, string>>;
}

/** The scope of the cursors: every listing parameter but the offset. */
function cursorScope(params: object): string {
  return JSON.stringify({ ...params, offset: undefined });
}

export function useAuditCursorPaging(
  page: number,
  setPage: (page: number) => void,
  params: object,
): AuditCursorPaging {
  const scope = cursorScope(params);
  const [remembered, setRemembered] = useState<RememberedCursors>({ scope, byPage: {} });
  const cursors = remembered.scope === scope ? remembered.byPage : {};
  const goTo = useCallback(
    (next: number, nextCursor: string | null | undefined) => {
      if (next === page + 1 && nextCursor) {
        setRemembered((previous) => ({
          scope,
          byPage: { ...(previous.scope === scope ? previous.byPage : {}), [next]: nextCursor },
        }));
      }
      setPage(next);
    },
    [page, setPage, scope],
  );
  return { cursor: page > 0 ? cursors[page] : undefined, goTo };
}

/**
 * The span list's parameters for one page: after the cursor (offset 0) when
 * the list is sorted by time and the page's cursor is known, else by offset.
 */
export function withCursor<TParams extends { readonly offset: number; readonly sortBy: string }>(
  params: TParams,
  cursor: string | undefined,
): TParams & { readonly cursor?: string } {
  if (cursor === undefined || params.sortBy !== KEYSET_SORT) return params;
  return { ...params, offset: 0, cursor };
}

/** What the active listing says about the next page and the cap (spans only). */
interface AuditSpanPaging {
  readonly totalCapped: boolean;
  readonly nextCursor: string | null;
  /** Paged by keyset: a null nextCursor means there is no next page. */
  readonly keyset: boolean;
}

export function spanPagingOf(
  viewMode: AuditViewMode,
  spans: AuditSpanPageView | undefined,
  sortBy: string,
): AuditSpanPaging {
  const keyset = viewMode === 'spans' && sortBy === KEYSET_SORT;
  if (viewMode !== 'spans' || spans === undefined) return { totalCapped: false, nextCursor: null, keyset };
  return { totalCapped: spans.totalCapped, nextCursor: spans.nextCursor, keyset };
}

interface AuditPageView extends AuditSpanPaging {
  readonly total: number;
  readonly page: number;
  readonly pageSize: number;
  readonly rowCount: number;
}

interface AuditPageRange {
  readonly label: string;
  readonly hasNext: boolean;
}

/**
 * The footer's "1–50 / 120" (or "/ more than 10 000") and whether Next is on:
 * an exact count says so; past the cap, the next cursor when paged by keyset,
 * else a full page.
 */
export function auditPageRange({
  total,
  totalCapped,
  nextCursor,
  keyset,
  page,
  pageSize,
  rowCount,
}: AuditPageView): AuditPageRange {
  const firstShown = rowCount === 0 ? 0 : page * pageSize + 1;
  const lastShown = page * pageSize + rowCount;
  const of = totalCapped
    ? t('pages.admin.audit.pagination.moreThan', 'more than {{total}}', { total: total.toLocaleString() })
    : String(total);
  const more = keyset ? nextCursor !== null : rowCount === pageSize;
  const hasNext = totalCapped ? more : (page + 1) * pageSize < total;
  return { label: `${firstShown}–${lastShown} / ${of}`, hasNext };
}

