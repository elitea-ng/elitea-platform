/**
 * When the budget banner reads (ADR-0076 S7c, #4914).
 *
 * It read every minute in every open shell. It now reads at load, after a
 * re-connect of the project stream (at most once a minute), again on a `budget.soft_alert` frame, and
 * polls (from a jittered start) only while no project stream is open.
 */
import type { ReactNode } from 'react';

import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';

import { useProjectBudgetWarning } from '../model/useProjectBudgetWarning';

const PROJECT = '00000007-0000-4000-8001-000000000000';
const BASE = 'https://elitea.example';
const globals = globalThis as unknown as Record<string, unknown>;

let registry: TestEventSourceRegistry;
let reads: number;
let warning: boolean;

function wrapper(queryClient: QueryClient) {
  return function Wrapper({ children }: { readonly children: ReactNode }): ReactNode {
    return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
  };
}

function mount(refetchOnWindowFocus = false) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0, refetchOnWindowFocus } } });
  return { queryClient, ...renderHook(() => useProjectBudgetWarning(PROJECT), { wrapper: wrapper(queryClient) }) };
}

/** The budget entry of the cache. */
function cached(queryClient: QueryClient): { readonly warning_active?: boolean } | undefined {
  return queryClient.getQueryData(['app-shell', 'project-budget', PROJECT]);
}

/** Let the pending reads settle without moving the fake clock a minute. */
async function settled(expected: number): Promise<void> {
  await waitFor(() => expect(reads).toBe(expected));
}

beforeEach(() => {
  registry = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: BASE, vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: BASE });
  reads = 0;
  warning = false;
  server.use(
    http.get('*/elitea_core/project_budget/prompt_lib/*/budget', () => {
      reads += 1;
      return HttpResponse.json({ warning_active: warning, warning_pct: 80, percent_used: warning ? 93 : 10, period_end: '2026-12-31' });
    }),
  );
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.spyOn(Math, 'random').mockReturnValue(0.999_999_999);
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
  registry.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
});

describe('useProjectBudgetWarning', () => {
  it('with the project stream open, no read for three minutes (the safety read is a quarter of an hour away)', async () => {
    const view = mount();
    await settled(1);
    act(() => { registry.emit('open'); });
    await act(async () => { await vi.advanceTimersByTimeAsync(3 * 60_000); });
    expect(reads).toBe(1);
    expect(cached(view.queryClient)?.warning_active).toBe(false);
  });

  it('a soft-alert frame updates the banner without a timer', async () => {
    const view = mount();
    await settled(1);
    act(() => { registry.emit('open'); });
    expect(cached(view.queryClient)?.warning_active).toBe(false);
    warning = true;
    act(() => { registry.emit('budget.soft_alert', JSON.stringify({ type: 'budget.soft_alert' })); });
    await settled(2);
    // The cache entry is what the banner reads: it holds the new answer.
    await waitFor(() => expect(cached(view.queryClient)?.warning_active).toBe(true), { timeout: 4_000 });
  });

  it('with no stream open it polls every minute, from a jittered start', async () => {
    mount();
    await settled(1);
    // The draw is the top of the range: the first poll is a minute out, never sooner than the draw says.
    await act(async () => { await vi.advanceTimersByTimeAsync(59_000); });
    expect(reads).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1_500); });
    await settled(2);
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    await settled(3);
  });

  it('the jittered start differs between shells: a low draw polls early', async () => {
    vi.spyOn(Math, 'random').mockReturnValue(0.1);
    mount();
    await settled(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(6_500); });
    await settled(2);
  });

  it('stops polling while the stream is open, and starts again when it drops', async () => {
    mount();
    await settled(1);
    act(() => { registry.emit('open'); });
    await act(async () => { await vi.advanceTimersByTimeAsync(5 * 60_000); });
    expect(reads).toBe(1);
    act(() => { registry.drop(); });
    await act(async () => { await vi.advanceTimersByTimeAsync(61_000); });
    await waitFor(() => expect(reads).toBeGreaterThanOrEqual(2));
  });

  it('a reconnect after a drop reads exactly once, and the first open reads nothing more', async () => {
    mount();
    await settled(1);
    act(() => { registry.emit('open'); });
    await act(async () => { await vi.advanceTimersByTimeAsync(2 * 60_000); });
    expect(reads).toBe(1);
    act(() => { registry.drop(); });
    act(() => { registry.emit('open'); });
    await settled(2);
    await act(async () => { await vi.advanceTimersByTimeAsync(2 * 60_000); });
    expect(reads).toBe(2);
  });

  it('a stream that is cut five times a second reads once a minute, not at each reconnect', async () => {
    mount();
    await settled(1);
    act(() => { registry.emit('open'); });
    const cutFor = async (seconds: number): Promise<void> => {
      for (let i = 0; i < seconds * 5; i += 1) {
        act(() => { registry.drop(); });
        act(() => { registry.emit('open'); });
        await act(async () => { await vi.advanceTimersByTimeAsync(200); });
      }
    };
    await cutFor(50);
    expect(reads).toBe(1);
    await cutFor(70);
    expect(reads).toBeGreaterThanOrEqual(2);
    expect(reads).toBeLessThanOrEqual(3);
  });

  it('a reconnect inside the minute is not forgotten: its read comes at the end of the minute', async () => {
    const view = mount();
    await settled(1);
    act(() => { registry.emit('open'); });
    warning = true;
    act(() => { registry.drop(); });
    act(() => { registry.emit('open'); });
    await act(async () => { await vi.advanceTimersByTimeAsync(50_000); });
    expect(reads).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(11_000); });
    await settled(2);
    await waitFor(() => expect(cached(view.queryClient)?.warning_active).toBe(true), { timeout: 4_000 });
  });

  it('with the stream open it still reads once every 15 minutes, so a banner goes away after a raised budget', async () => {
    const view = mount();
    await settled(1);
    act(() => { registry.emit('open'); });
    warning = true;
    await act(async () => { await vi.advanceTimersByTimeAsync(14 * 60_000); });
    expect(reads).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(61_000); });
    await settled(2);
    await waitFor(() => expect(cached(view.queryClient)?.warning_active).toBe(true), { timeout: 4_000 });
    await act(async () => { await vi.advanceTimersByTimeAsync(15 * 60_000); });
    await settled(3);
  });

  it('with the stream open, coming back to the tab reads the budget again (the app default is not turned off)', async () => {
    mount(true);
    await settled(1);
    act(() => { registry.emit('open'); });
    act(() => { focusManager.setFocused(false); });
    act(() => { focusManager.setFocused(true); });
    await settled(2);
  });
});
