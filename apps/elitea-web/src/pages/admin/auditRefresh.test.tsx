/**
 * Refresh moves a relative window (ADR-0058 E10.7, issue 2479): with a
 * preset active, Refresh re-runs it against the clock, on the page and in
 * the user/project drawer, and the reads ask for the moved window; a
 * hand-edited range stays put. The clock is faked (Date only), so no test
 * reads the wall clock.
 */
import type { ReactNode } from 'react';

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { useAdminAuditTrailPage } from './useAdminAuditTrailPage';
import { useAuditDrawer, type AuditDrawerPin } from './useAuditDrawer';

const START = new Date('2026-03-04T10:00:00Z');
const TEN_MINUTES = 10 * 60_000;
const PIN: AuditDrawerPin = { projectId: '00000007-0000-4000-8001-000000000000' };

let traceReads: URL[] = [];

function wrapper({ children }: { readonly children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

function lastWindow(): { from: string | null; to: string | null } {
  const last = traceReads.at(-1);
  return { from: last?.searchParams.get('date_from') ?? null, to: last?.searchParams.get('date_to') ?? null };
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(START);
  traceReads = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  const empty = { rows: [], total: 0 };
  const heatmap = { data: [], metadata: null };
  server.use(
    http.get('*/elitea_core/audit_traces/administration', ({ request }) => {
      traceReads.push(new URL(request.url));
      return HttpResponse.json(empty);
    }),
    http.get('*/elitea_core/audit/administration', () => HttpResponse.json(empty)),
    http.get('*/elitea_core/audit_trace_heatmap/administration', () => HttpResponse.json(heatmap)),
    http.get('*/elitea_core/audit_heatmap/administration', () => HttpResponse.json(heatmap)),
  );
});

afterEach(() => {
  vi.useRealTimers();
  resetGeneratedClient();
});

describe('Audit Trail › Refresh', () => {
  it('re-runs the 30m preset on the page: both bounds move with the clock', async () => {
    const { result } = renderHook(() => useAdminAuditTrailPage(), { wrapper });
    act(() => result.current.onPresetSelect('30m'));
    act(() => result.current.onApply());
    await waitFor(() => expect(lastWindow().to).toBe(START.toISOString()));
    const before = lastWindow();

    vi.setSystemTime(new Date(START.getTime() + TEN_MINUTES));
    act(() => result.current.onRefresh());

    const moved = new Date(START.getTime() + TEN_MINUTES).toISOString();
    await waitFor(() => expect(lastWindow().to).toBe(moved));
    expect(Date.parse(lastWindow().from ?? '') - Date.parse(before.from ?? '')).toBe(TEN_MINUTES);
    expect(result.current.draftFilters.dateTo.toISOString()).toBe(moved);
    expect(result.current.activePreset).toBe('30m');
  });

  it('keeps a hand-edited range where it is', async () => {
    const { result } = renderHook(() => useAdminAuditTrailPage(), { wrapper });
    const from = new Date('2026-03-01T00:00:00Z');
    act(() => result.current.onDraftChange('dateFrom', from));
    act(() => result.current.onApply());
    await waitFor(() => expect(lastWindow().from).toBe(from.toISOString()));
    const reads = traceReads.length;

    vi.setSystemTime(new Date(START.getTime() + TEN_MINUTES));
    act(() => result.current.onRefresh());

    await waitFor(() => expect(traceReads.length).toBeGreaterThan(reads));
    expect(lastWindow().from).toBe(from.toISOString());
    expect(result.current.activePreset).toBeNull();
  });

  it('re-runs the 30m preset in the drawer', async () => {
    const { result } = renderHook(() => useAuditDrawer(PIN), { wrapper });
    act(() => result.current.onPresetSelect('30m'));
    act(() => result.current.onApply());
    await waitFor(() => expect(result.current.appliedRange.dateTo.toISOString()).toBe(START.toISOString()));
    const before = result.current.appliedRange.dateFrom.getTime();

    vi.setSystemTime(new Date(START.getTime() + TEN_MINUTES));
    act(() => result.current.onRefresh());

    const moved = new Date(START.getTime() + TEN_MINUTES).toISOString();
    await waitFor(() => expect(result.current.appliedRange.dateTo.toISOString()).toBe(moved));
    expect(result.current.appliedRange.dateFrom.getTime() - before).toBe(TEN_MINUTES);
    await waitFor(() => expect(lastWindow().to).toBe(moved));
  });
});
