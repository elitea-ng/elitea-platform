/**
 * Settings › Security (ADR-0058 E5.11, issue 2413): the list binds to the
 * selected project's routes only. Every request the page and its drawer send
 * is recorded: none is a central (`/console/`) route, none names another
 * project, and the list never sends a `project_id` filter.
 */
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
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
  describe('a signal link naming a project (?project_id=)', () => {
    const A = '00000007-0000-4000-8001-000000000000';
    const B = '00000008-0000-4000-8001-000000000000';
    const OTHER = '00000009-0000-4000-8001-000000000000';

    beforeEach(() => {
      server.use(
        http.get('*/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ public_project_id: A })),
        http.get('*/projects/project/default', () =>
          HttpResponse.json([
            { id: A, name: 'Project A', suspended: false },
            { id: B, name: 'Project B', suspended: false },
          ]),
        ),
      );
    });

    it('shows the list with no notice when the link names the selected project', async () => {
      renderAdminRoute(<ProjectSecurityContent linkProjectId={A} />);
      await screen.findByTestId(`security-signal-open-${FIRST.signal_id}`);
      expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    });

    it('names both projects, holds the list back, and shows it after the switch', async () => {
      renderAdminRoute(<ProjectSecurityContent linkProjectId={B} />);
      const alert = await screen.findByRole('alert');
      expect(alert).toHaveTextContent('This link is for Project B, but Project A is selected.');
      expect(screen.queryByTestId(`security-signal-open-${FIRST.signal_id}`)).not.toBeInTheDocument();
      fireEvent.click(within(alert).getByRole('button', { name: 'Switch to Project B' }));
      expect(useSelectedProjectStore.getState().project).toEqual({ id: B, name: 'Project B' });
      await screen.findByTestId(`security-signal-open-${FIRST.signal_id}`);
      expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    });

    it('says plainly that a project the person cannot open cannot be opened, and offers no switch', async () => {
      renderAdminRoute(<ProjectSecurityContent linkProjectId={OTHER} />);
      const alert = await screen.findByRole('alert');
      expect(alert).toHaveTextContent('which you cannot open');
      expect(within(alert).queryByRole('button', { name: /Switch to/ })).not.toBeInTheDocument();
      expect(screen.queryByTestId(`security-signal-open-${FIRST.signal_id}`)).not.toBeInTheDocument();
    });

    it('treats a malformed id as no link at all', async () => {
      renderAdminRoute(<ProjectSecurityContent linkProjectId="not-a-project" />);
      await screen.findByTestId(`security-signal-open-${FIRST.signal_id}`);
      expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    });
  });
});
