/**
 * The live feed of the signal list (ADR-0058 E5.12, issue 2414): a frame on
 * `GET /admin/security_signals/stream` counts towards the "New signals" bar,
 * and showing them reads the list again. The project view counts only its
 * project's frames; a reconnect reads the list again.
 */
import { useState } from 'react';

import { fireEvent, screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getListSecuritySignalsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { mountAdmin, setUpAccess } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { SecuritySignalList } from './SecuritySignalList';

const globals = globalThis as unknown as Record<string, unknown>;
const NEW_ID = '66666666-6666-4666-8666-666666666666';
const OTHER_ID = '77777777-7777-4777-8777-777777777777';

let registry: TestEventSourceRegistry;

function frame(signalId: string, projectId: number | null): string {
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
  return <SecuritySignalList projectId={7} selectedId={selected} onSelect={setSelected} />;
}

beforeEach(() => {
  registry = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '1' };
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
    expect(source?.url).toBe('/api/v2/admin/security_signals/stream');
    source!.emit('open');
    expect(screen.queryByTestId('security-signals-new')).toBeNull();

    registry.emit('security_signal.recorded', frame(NEW_ID, 7));
    registry.emit('security_signal.recorded', frame(NEW_ID, 7));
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

  it('counts only its own project in the project view', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    countReads('*/elitea_core/security_signals/prompt_lib/:projectId');
    renderAdminRoute(<ProjectHarness />);
    await screen.findByTestId('security-signals-table', undefined, { timeout: 15_000 });
    registry.emit('open');
    registry.emit('security_signal.recorded', frame(OTHER_ID, 8));
    registry.emit('security_signal.recorded', frame(OTHER_ID, null));
    expect(screen.queryByTestId('security-signals-new')).toBeNull();
    registry.emit('security_signal.recorded', frame(NEW_ID, 7));
    expect(await screen.findByTestId('security-signals-new')).toHaveAttribute('data-count', '1');
  }, testTimeout(30_000));
});
