/**
 * Test harness of the Access page (R3.9b, R3.9c; issues 2615 and 2616): the
 * REAL admin router (the page keeps its tab in the URL), the console
 * document of the global administrator, with the actions a test names.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import { render, screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';

import { getGetAdministratorRoleSuggestionMockHandler } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import type { AdminConsoleAction } from '../api/adminConsoleApi';
import { createAdminRouter } from '../router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const GO_TESTDATA = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata');

/** A golden of the Go adminaccess tests, the server's own answer. */
function golden(path: string): Record<string, unknown> {
  return JSON.parse(readFileSync(join(GO_TESTDATA, path), 'utf8')) as Record<string, unknown>;
}

interface AdminUiConfigWindow {
  admin_ui_config?: { user_name?: string; user_id?: string };
}

/** The signed-in operator the handler injects. */
function setOperator(userId?: string): void {
  (window as unknown as AdminUiConfigWindow).admin_ui_config = {
    user_name: 'ops@example.com',
    ...(userId === undefined ? {} : { user_id: userId }),
  };
}

/** The global administrator's document with exactly `actions`, and the operator. */
export function setActions(actions: readonly AdminConsoleAction[], userId?: string): void {
  setOperator(userId);
  server.use(
    http.get('*/console/capabilities', () =>
      HttpResponse.json({ ...golden('console/super_admin.golden.json'), actions: [...actions] }),
    ),
  );
}

/**
 * Mounts the admin router at `path`; `gcTime` is the client default (0: no
 * cache between mounts), and `settled` the test id it waits for.
 */
export async function mountAdmin(path: string, gcTime = 0, settled = 'admin-nav'): Promise<void> {
  window.history.replaceState(null, '', `/console${path}`);
  const router = createAdminRouter();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId(settled);
}

/** Before each test: the global administrator's document, and the role definitions golden. */
export function setUpAccess(): void {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  setOperator();
  server.use(
    http.get('*/console/capabilities', () => HttpResponse.json(golden('console/super_admin.golden.json'))),
    http.get('*/console/access/role-definitions', () =>
      HttpResponse.json(golden('role-definitions/builtin-roles.golden.json')),
    ),
    // The narrow role suggestion of an administrator row (issue 2620): the
    // v2.yaml example.
    getGetAdministratorRoleSuggestionMockHandler(),
  );
}

export function tearDownAccess(): void {
  resetGeneratedClient();
  delete (window as unknown as AdminUiConfigWindow).admin_ui_config;
}
