/**
 * The live feed of the signal list (ADR-0058 E5.12, issue 2414): a frame on
 * `GET /console/security_signals/stream` counts towards the "New signals" bar,
 * and showing them reads the list again. Only the administration console
 * follows the feed: the project view opens no stream. The list counts only
 * the frames its filters would list; a
 * reconnect reads the list again, and the list is read on a timer only while
 * the stream is closed for good.
 */
import { useState } from 'react';

import { fireEvent, screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getListSecuritySignalsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { mountAdmin, setUpAccess } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { frameMatchesFilters } from './api/securitySignalLiveApi';
import { NO_SECURITY_SIGNAL_FILTERS } from './api/securitySignalListApi';
import { SecuritySignalList } from './SecuritySignalList';

const globals = globalThis as unknown as Record<string, unknown>;
const NEW_ID = '66666666-6666-4666-8666-666666666666';
const P7 = '00000007-0000-4000-8001-000000000000';
const P8 = '00000008-0000-4000-8001-000000000000';
const OTHER_ID = '77777777-7777-4777-8777-777777777777';

let registry: TestEventSourceRegistry;

function frame(signalId: string, projectId: string | null): string {
  return JSON.stringify({ signal_id: signalId, project_id: projectId, type: 'prompt.injection', severity: 'high' });
}

/** Counts the reads of a list route. */
function countReads(path: string): { reads: number } {
  const counter = { reads: 0 };
  server.use(
    http.get(path, () => {
      counter.reads += 1;
      return HttpResponse.json(getListSecuritySignalsResponseMock());
    }),
  );
  return counter;
}

function ProjectHarness() {
  const [selected, setSelected] = useState<string | null>(null);
  return <SecuritySignalList projectId={'00000007-0000-4000-8001-000000000000'} selectedId={selected} onSelect={setSelected} />;
}

beforeEach(() => {
  registry = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
  resetConfigForTests();
  setUpAccess();
});

afterEach(() => {
  registry.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the security signal live feed', () => {
  it('counts each new signal once and reads the list again on Show', async () => {
    const list = countReads('*/admin/security_signals');
    await mountAdmin('/security/signals/list');
    await screen.findByTestId('security-signals-table', undefined, { timeout: 15_000 });
    const [source] = registry.getOpen();
    expect(source?.url).toBe('/api/v2/console/security_signals/stream');
    source!.emit('open');
    expect(screen.queryByTestId('security-signals-new')).toBeNull();

    registry.emit('security_signal.recorded', frame(NEW_ID, P7));
    registry.emit('security_signal.recorded', frame(NEW_ID, P7));
    registry.emit('security_signal.recorded', frame(OTHER_ID, null));
    registry.emit('security_signal.recorded', 'not json');
    const bar = await screen.findByTestId('security-signals-new');
    expect(bar).toHaveAttribute('data-count', '2');
    expect(bar).toHaveTextContent('New signals: 2');

    const before = list.reads;
    fireEvent.click(screen.getByTestId('security-signals-show-new'));
    await waitFor(() => expect(list.reads).toBeGreaterThan(before));
    expect(screen.queryByTestId('security-signals-new')).toBeNull();
  }, testTimeout(30_000));

  it('reads the list again when the stream comes back after a drop', async () => {
    const list = countReads('*/admin/security_signals');
    await mountAdmin('/security/signals/list');
    await screen.findByTestId('security-signals-table', undefined, { timeout: 15_000 });
    registry.emit('open');
    const before = list.reads;
    registry.drop();
    registry.emit('open');
    await waitFor(() => expect(list.reads).toBeGreaterThan(before));
  }, testTimeout(30_000));

  it('opens no stream in the project view, which calls the project routes only', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const project = countReads('*/elitea_core/security_signals/prompt_lib/:projectId');
    renderAdminRoute(<ProjectHarness />);
    await screen.findByTestId('security-signals-table', undefined, { timeout: 15_000 });
    expect(project.reads).toBeGreaterThan(0);
    expect(registry.getSources()).toHaveLength(0);
    expect(registry.emit('security_signal.recorded', frame(NEW_ID, P7))).toBe(0);
    expect(screen.queryByTestId('security-signals-new')).toBeNull();
  }, testTimeout(30_000));

  it('reads the list on a timer only while the stream is closed for good', async () => {
    const interval = vi.spyOn(window, 'setInterval');
    const timers = () => interval.mock.calls.filter(([, ms]) => ms === 120_000).length;
    try {
      countReads('*/admin/security_signals');
      await mountAdmin('/security/signals/list');
      await screen.findByTestId('security-signals-table', undefined, { timeout: 15_000 });
      registry.emit('open');
      registry.drop();
      registry.emit('open');
      expect(timers()).toBe(0);
      registry.fail();
      await waitFor(() => expect(timers()).toBe(1));
    } finally {
      interval.mockRestore();
    }
  }, testTimeout(30_000));
});

describe('frameMatchesFilters', () => {
  const frameOf = (projectId: string | null) =>
    ({ signal_id: NEW_ID, project_id: projectId, type: 'prompt.injection', severity: 'high' }) as const;
  const now = new Date(2026, 11, 14, 12, 0, 0);
  const none = NO_SECURITY_SIGNAL_FILTERS;

  it('counts a frame the filters would list', () => {
    expect(frameMatchesFilters(frameOf(P7), undefined, true, now)).toBe(true);
    expect(frameMatchesFilters(frameOf(P7), none, true, now)).toBe(true);
    expect(frameMatchesFilters(frameOf(P7), { ...none, type: ' prompt.injection ', severity: 'high', project: P7 }, true, now)).toBe(true);
    expect(frameMatchesFilters(frameOf(null), { ...none, platform: 'include' }, true, now)).toBe(true);
    expect(frameMatchesFilters(frameOf(null), { ...none, project: P7, platform: 'include' }, true, now)).toBe(true);
    expect(frameMatchesFilters(frameOf(P7), { ...none, to: '2026-12-14' }, true, now)).toBe(true);
    // Filters a frame cannot answer count it.
    expect(frameMatchesFilters(frameOf(P7), { ...none, category: 'access', triage: 'dismissed', agent: '3' }, true, now)).toBe(true);
  });

  it('leaves out a frame the filters would not list', () => {
    expect(frameMatchesFilters(frameOf(P7), { ...none, severity: 'critical' }, true, now)).toBe(false);
    expect(frameMatchesFilters(frameOf(P7), { ...none, type: 'access.authz_denied' }, true, now)).toBe(false);
    expect(frameMatchesFilters(frameOf(P7), { ...none, project: P8 }, true, now)).toBe(false);
    expect(frameMatchesFilters(frameOf(P7), { ...none, platform: 'include' }, true, now)).toBe(false);
    expect(frameMatchesFilters(frameOf(null), { ...none, project: P7 }, true, now)).toBe(false);
    expect(frameMatchesFilters(frameOf(P7), { ...none, to: '2026-12-13' }, true, now)).toBe(false);
  });

  it('ignores the project filter in a project view', () => {
    expect(frameMatchesFilters(frameOf(P7), { ...none, project: P8 }, false, now)).toBe(true);
  });
});

describe('a feed the server reports as degraded', () => {
  const DEGRADED = JSON.stringify({ reason: 'publish_failing' });

  it('shows a note and reads the list on the timer until a signal frame arrives', async () => {
    const interval = vi.spyOn(window, 'setInterval');
    const timers = () => interval.mock.calls.filter(([, ms]) => ms === 120_000).length;
    try {
      const list = countReads('*/admin/security_signals');
      await mountAdmin('/security/signals/list');
      await screen.findByTestId('security-signals-table', undefined, { timeout: 15_000 });
      registry.emit('open');
      expect(screen.queryByTestId('security-signals-degraded')).toBeNull();
      expect(timers()).toBe(0);

      registry.emit('security_signal.degraded', 'not json');
      registry.emit('security_signal.degraded', JSON.stringify({ nope: 1 }));
      expect(screen.queryByTestId('security-signals-degraded')).toBeNull();

      registry.emit('security_signal.degraded', DEGRADED);
      expect(await screen.findByTestId('security-signals-degraded')).toHaveTextContent('Live updates are paused');
      await waitFor(() => expect(timers()).toBe(1));
      // The server repeats the report on each heartbeat: one timer, not one per report.
      registry.emit('security_signal.degraded', DEGRADED);
      expect(timers()).toBe(1);

      const before = list.reads;
      registry.emit('security_signal.recorded', frame(NEW_ID, P7));
      await waitFor(() => expect(screen.queryByTestId('security-signals-degraded')).toBeNull());
      // The report ended: the list is read once more, which also lists the signal.
      await waitFor(() => expect(list.reads).toBeGreaterThan(before));
      expect(screen.queryByTestId('security-signals-new')).toBeNull();
    } finally {
      interval.mockRestore();
    }
  }, testTimeout(30_000));

  it('stops by itself when the report is no longer repeated', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const list = countReads('*/admin/security_signals');
      await mountAdmin('/security/signals/list');
      await screen.findByTestId('security-signals-table', undefined, { timeout: 15_000 });
      registry.emit('open');
      registry.emit('security_signal.degraded', DEGRADED);
      await screen.findByTestId('security-signals-degraded');
      const before = list.reads;
      await vi.advanceTimersByTimeAsync(91_000);
      await waitFor(() => expect(screen.queryByTestId('security-signals-degraded')).toBeNull());
      await waitFor(() => expect(list.reads).toBeGreaterThan(before));
    } finally {
      vi.useRealTimers();
    }
  }, testTimeout(30_000));
});
