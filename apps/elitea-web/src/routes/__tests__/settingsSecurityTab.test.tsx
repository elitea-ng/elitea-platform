/**
 * settingsSecurityTab.test.tsx
 *
 * The COMPOSITION ROOT for the Settings › Security gate (ADR-0058 E5.11,
 * issue 2413) on a DIRECT LOAD: the selected project is hydrated from storage
 * in an effect after the first render, so the layout's first render has no
 * project. The permission hook calls "no project" settled, and the layout read
 * that as "the list answered, and the permission is not in it": a direct link
 * or a reload of `/settings/security` redirected to General before the project
 * was selected, whatever the caller held. The visual cases met exactly that.
 *
 * Drives the real route tree with the real store and the persisted selection,
 * and asserts on WHERE THE ROUTER ENDS UP.
 */
import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { AuthContext, RouterContext } from '@/app/router-context';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { getListSecuritySignalsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { writePersistedProject } from '@/shared/lib/selectedProjectPersistence';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { routeTree } from '../../routeTree.gen';
import { server } from '../../test/setup';

const BASE = 'http://elitea.test/api/v2';
const PUBLIC_PROJECT_ID = '00000011-0000-4000-8001-000000000000';
const PROJECT_ID = '00000001-0000-4000-8001-000000000000';
const PROJECTS = [{ id: PROJECT_ID, name: 'Default Project', owner_id: '00000001-0000-4000-8001-000000000000', suspended: false, create_success: true }];

const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const auth: AuthContext = {
  getUser: () => ({ id: '00000001-0000-4000-8001-000000000000', personal_project_id: '00000001-0000-4000-8001-000000000000' }),
  getSelectedProjectId: () => undefined,
};

function mountSecurityTab() {
  const history = createMemoryHistory({ initialEntries: ['/settings/security'] });
  const router = createRouter({ routeTree, history, context: { auth } satisfies RouterContext });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <CssBaseline />
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return router;
}

function servePermissions(names: readonly string[]): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/00000001-0000-4000-8001-000000000000`, () =>
      HttpResponse.json(names.map((name) => ({ name, description: '', enabled: true }))),
    ),
  );
}

beforeEach(() => {
  resetConfigForTests();
  vi.stubEnv('VITE_SERVER_URL', 'https://elitea.example');
  vi.stubEnv('VITE_BASE_URI', '/app/');
  vi.stubEnv('VITE_PUBLIC_PROJECT_ID', PUBLIC_PROJECT_ID);
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/projects/project/default/${PUBLIC_PROJECT_ID}`, () => HttpResponse.json(PROJECTS)),
    http.get(`${BASE}/elitea_core/security_signals/prompt_lib/00000001-0000-4000-8001-000000000000`, () => HttpResponse.json(getListSecuritySignalsResponseMock())),
  );
  // Selected in an earlier session: the store starts empty and the shell
  // hydrates it after the first render, as on a reload.
  useSelectedProjectStore.setState({ project: null });
  writePersistedProject({ id: PROJECT_ID, name: 'Default Project' });
});

afterEach(() => {
  resetGeneratedClient();
  resetConfigForTests();
  vi.unstubAllEnvs();
  useSelectedProjectStore.setState({ project: null });
  window.localStorage.clear();
  window.sessionStorage.clear();
  queryClient.clear();
});

describe('Settings › Security on a direct load', () => {
  it('stays on the page for a holder of the permission while the selection hydrates', async () => {
    servePermissions(['security.signals.project.view']);
    const router = mountSecurityTab();

    expect(await screen.findByTestId('settings-security', undefined, { timeout: 15_000 })).toHaveAttribute('data-project-id', '00000001-0000-4000-8001-000000000000');
    expect(await screen.findByRole('button', { name: 'Security' })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/settings/security');
  }, 30_000);

  it('still redirects to General once the list answers without the permission', async () => {
    servePermissions(['projects.projects.project.view']);
    const router = mountSecurityTab();

    await waitFor(() => expect(router.state.location.pathname).toBe('/settings/project-general'), { timeout: 15_000 });
    expect(screen.queryByRole('button', { name: 'Security' })).not.toBeInTheDocument();
  }, 30_000);
});
