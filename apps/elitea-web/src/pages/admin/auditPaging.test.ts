/**
 * The Audit Trail paging helpers (ADR-0058 E11.6b, issue 2714): remembered
 * cursors belong to one set of filters, sort and page size, and past the
 * count cap "Next" follows the server's next cursor when paged by keyset.
 */
import { describe, expect, it } from 'vitest';
import { act, renderHook } from '@testing-library/react';

import { auditPageRange, useAuditCursorPaging } from './auditPaging';

describe('useAuditCursorPaging', () => {
  it('never sends a cursor remembered under other filters', () => {
    let page = 0;
    const setPage = (next: number) => {
      page = next;
    };
    const { result, rerender } = renderHook(
      ({ current, params }: { current: number; params: object }) => useAuditCursorPaging(current, setPage, params),
      { initialProps: { current: 0, params: { action: 'a', sortBy: 'timestamp', offset: 0 } } },
    );
    act(() => result.current.goTo(1, 'cursor-under-a'));
    rerender({ current: page, params: { action: 'a', sortBy: 'timestamp', offset: 50 } });
    expect(result.current.cursor).toBe('cursor-under-a');

    // Filter B, page 1, reached with no cursor recorded: none is sent.
    rerender({ current: 1, params: { action: 'b', sortBy: 'timestamp', offset: 50 } });
    expect(result.current.cursor).toBeUndefined();
    // And going back to filter A starts fresh too once B recorded a cursor.
    act(() => result.current.goTo(2, 'cursor-under-b'));
    rerender({ current: 1, params: { action: 'a', sortBy: 'timestamp', offset: 50 } });
    expect(result.current.cursor).toBeUndefined();
  });
});

describe('auditPageRange', () => {
  const base = { total: 10000, totalCapped: true, page: 4, pageSize: 50, rowCount: 50 };

  it('offers no next page after a full last page paged by keyset', () => {
    expect(auditPageRange({ ...base, keyset: true, nextCursor: null }).hasNext).toBe(false);
    expect(auditPageRange({ ...base, keyset: true, nextCursor: 'c' }).hasNext).toBe(true);
  });

  it('follows a full page when paged by offset past the cap', () => {
    expect(auditPageRange({ ...base, keyset: false, nextCursor: null }).hasNext).toBe(true);
    expect(auditPageRange({ ...base, keyset: false, nextCursor: null, rowCount: 20 }).hasNext).toBe(false);
  });

  it('uses the exact count below the cap', () => {
    const exact = { ...base, total: 250, totalCapped: false, keyset: true, nextCursor: 'c' };
    expect(auditPageRange(exact).hasNext).toBe(false);
    expect(auditPageRange({ ...exact, page: 3 }).hasNext).toBe(true);
  });
});
