/**
 * Settings › Security (ADR-0058 E5.11, issue 2413): the list binds to the
 * selected project's routes only. Every request the page and its drawer send
 * is recorded: none is a central (`/console/`) route, none names another
 * project, and the list never sends a `project_id` filter.
 */
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getGetSecuritySignalResponseMock,
  getListSecuritySignalsResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type { SecuritySignalSummary } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { renderAdminRoute } from '../admin/__tests__/testRouter';
import { ProjectSecurityContent } from './ProjectSecurity';

const LIST = getListSecuritySignalsResponseMock();
const [FIRST] = LIST.signals as [SecuritySignalSummary];
const BASE = getGetSecuritySignalResponseMock();
/** A detail that carries an evidence reference: its drawer would consult the console in the console. */
const DETAIL = { ...BASE, project_id: '00000007-0000-4000-8001-000000000000', signal: { ...BASE.signal, evidence: { ref: 'cGF5bG9hZA.c2lnbmF0dXJl' } } };

let paths: string[];
let queries: URLSearchParams[];

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  useSelectedProjectStore.setState({ project: { id: '00000007-0000-4000-8001-000000000000', name: 'Project A' } });
  paths = [];
  queries = [];
  server.events.on('request:start', ({ request }) => {
    const url = new URL(request.url);
    paths.push(url.pathname);
    if (/\/security_signals\/prompt_lib\/[0-9a-f-]{36}$/.test(url.pathname)) queries.push(url.searchParams);
  });
  server.use(
    http.get('*/elitea_core/security_signals/prompt_lib/:projectId', () => HttpResponse.json(LIST)),
    http.get('*/elitea_core/security_signals/prompt_lib/:projectId/:signalId', () => HttpResponse.json(DETAIL)),
  );
});

afterEach(() => {
  server.events.removeAllListeners();
  useSelectedProjectStore.setState({ project: null });
  resetGeneratedClient();
});

describe('Settings › Security', () => {
  it('reads only the selected project’s routes, the list and the drawer alike', async () => {
    renderAdminRoute(<ProjectSecurityContent />);
    fireEvent.click(await screen.findByTestId(`security-signal-open-${FIRST.signal_id}`));
    await screen.findByTestId('security-signal-evidence');
    await waitFor(() => expect(paths.some((path) => path.endsWith(`/security_signals/prompt_lib/00000007-0000-4000-8001-000000000000/${FIRST.signal_id}`))).toBe(true));

    expect(paths.filter((path) => path.includes('/console/'))).toEqual([]);
    const projectPaths = paths.filter((path) => /\/prompt_lib\/[0-9a-f]{8}-/.test(path));
    expect(projectPaths.length).toBeGreaterThan(0);
    expect(projectPaths.every((path) => /\/prompt_lib\/00000007-0000-4000-8001-000000000000(\/|$)/.test(path))).toBe(true);
    expect(queries.length).toBeGreaterThan(0);
    expect(queries.every((query) => query.get('project_id') === null)).toBe(true);
    // The project view has no project filter and no triage form.
    expect(screen.queryByTestId('security-signals-project')).toBeNull();
    expect(screen.queryByTestId('security-signal-review-form')).toBeNull();
  }, testTimeout(30_000));

  it('reads nothing while no project is selected', async () => {
    useSelectedProjectStore.setState({ project: null });
    renderAdminRoute(<ProjectSecurityContent />);
    expect(await screen.findByTestId('settings-security')).toHaveAttribute('data-project-id', '');
    expect(screen.queryByTestId('security-signals-list')).toBeNull();
    expect(paths.filter((path) => path.includes('security_signals'))).toEqual([]);
  });
});
