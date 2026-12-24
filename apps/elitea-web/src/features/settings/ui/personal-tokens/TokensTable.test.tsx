/**
 * TokensTable.test.tsx — the administration column of the token list
 * (ADR-0059 R4.2, issue 2548).
 *
 * `inherit` ended with the sunset: the list never shows it. A stale server
 * that still sends the value, and an `inherit_ends_on` date with it, is
 * rendered as "None", which is what such a token holds.
 */
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { AuthContext, RouterContext } from '@/app/router-context';
import { AppProviders } from '@/app/providers/AppProviders';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';

import { server } from '../../../../test/setup';
import { TokensTable } from './TokensTable';

const BASE = '/api/v2';
const TOKEN_PATH = `${BASE}/auth/token/`;

const globals = globalThis as unknown as Record<string, unknown>;

function mountTable(): void {
  const auth: AuthContext = {
    getUser: () => ({ id: 'u1', personal_project_id: 'p1', permissions: [], publicPermissions: [] }),
    getSelectedProjectId: () => '',
  };
  const rootRoute = createRootRoute();
  const route = createRoute({
    getParentRoute: () => rootRoute,
    path: '/settings/tokens',
    component: () => <TokensTable search="" />,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([route]),
    history: createMemoryHistory({ initialEntries: ['/settings/tokens'] }),
    context: { auth } satisfies RouterContext,
  });
  render(
    <AppProviders>
      <RouterProvider router={router} />
    </AppProviders>,
  );
}

beforeEach(() => {
  resetConfigForTests();
  globals['elitea_ui_config'] = { vite_server_url: 'https://elitea.example', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
  resetConfigForTests();
  delete globals['elitea_ui_config'];
});

describe('a value the server no longer sends', () => {
  const token = { token: '...abc1234', expires: null, project_id: null, admin_scopes: [] };

  it('renders a stale inherit token as None, with no end date', async () => {
    server.use(
      http.get(TOKEN_PATH, () =>
        HttpResponse.json([
          { ...token, uuid: 'u-1', name: 'stale', admin_access: 'inherit', inherit_ends_on: '2027-01-31' },
          { ...token, uuid: 'u-2', name: 'scoped', admin_access: 'scoped', admin_scopes: ['access.roles.view'] },
        ]),
      ),
    );
    mountTable();

    expect(await screen.findByRole('columnheader', { name: 'Administration' })).toBeInTheDocument();
    expect(screen.queryByTestId('token-admin-inherit')).not.toBeInTheDocument();
    expect(screen.queryByText(/until/)).not.toBeInTheDocument();
    expect(screen.getByText('None')).toBeInTheDocument();
    expect(screen.getByText('access.roles.view')).toBeInTheDocument();
  });
});

describe('sorting', () => {
  const token = { token: '...abc1234', project_id: null, admin_scopes: [], admin_access: 'none' };
  const names = (): string[] =>
    screen
      .getAllByRole('row')
      .slice(1)
      .map((row) => within(row).getAllByRole('cell')[0]?.textContent ?? '');

  it('sorts by name both ways, and by expiry with ties A to Z', async () => {
    server.use(
      http.get(TOKEN_PATH, () =>
        HttpResponse.json([
          { ...token, uuid: 'u-1', name: 'zeta', expires: null },
          { ...token, uuid: 'u-2', name: 'dated', expires: '2099-01-01T00:00:00Z' },
          { ...token, uuid: 'u-3', name: 'alpha', expires: null },
          { ...token, uuid: 'u-4', name: 'Mid', expires: null },
        ]),
      ),
    );
    mountTable();

    expect(await screen.findByText('zeta')).toBeInTheDocument();
    expect(names()).toEqual(['alpha', 'dated', 'Mid', 'zeta']);
    fireEvent.click(screen.getByRole('button', { name: 'Token name' }));
    expect(names()).toEqual(['zeta', 'Mid', 'dated', 'alpha']);
    // A token that never expires sorts first when ascending; the three of them stay A to Z.
    fireEvent.click(screen.getByRole('button', { name: 'Expiration' }));
    expect(names()).toEqual(['alpha', 'Mid', 'zeta', 'dated']);
  });
});

describe('the legacy format badge (issue 2961)', () => {
  const token = { expires: null, project_id: null, admin_scopes: [], admin_access: 'none' };

  it('marks a legacy token and no other', async () => {
    server.use(
      http.get(TOKEN_PATH, () =>
        HttpResponse.json([
          { ...token, uuid: 'u-1', name: 'old', token: '…', format: 'legacy' },
          { ...token, uuid: 'u-2', name: 'new', token: 'elitea_pat_7_…', format: 'v2' },
          { ...token, uuid: 'u-3', name: 'older-server', token: '...abc1234' },
        ]),
      ),
    );
    mountTable();

    expect(await screen.findByText('old')).toBeInTheDocument();
    const oldRow = screen.getAllByRole('row').find((row) => within(row).queryByText('old') !== null);
    if (oldRow === undefined) throw new Error('the legacy token has no row');
    expect(within(oldRow).getByTestId('token-legacy-format')).toHaveTextContent('Legacy format');
    expect(within(oldRow).getByText('…')).toBeInTheDocument();
    expect(screen.getAllByTestId('token-legacy-format')).toHaveLength(1);
    expect(screen.getByText('elitea_pat_7_…')).toBeInTheDocument();
  });
});
