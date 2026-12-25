/**
 * The Integration guard (PERM-059), now a component that follows the server's
 * public project (#3962) and waits for its answer.
 *
 * `SkillsPublicProjectGuard` (PERM-058) was removed: Skills access is governed
 * by backend RBAC (`models.applications.skills.list`).
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import { render, screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import * as runtimeConfig from '@/shared/config';
import { server } from '@/test/setup';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { IntegrationProjectGuard } from './PublicProjectGuards';

const SETTINGS_URL = '*/elitea_core/platform_settings/prompt_lib';

function mockConfig(allowProjectOwnLlms: boolean): void {
  vi.spyOn(runtimeConfig, 'getConfig').mockReturnValue({
    status: 'ok',
    config: {
      vite_server_url: '/api/v2',
      vite_base_uri: '/',
      // The image says one project; the server (below) says another.
      vite_public_project_id: '00000099-0000-4000-8001-000000000000',
      allow_project_own_llms: allowProjectOwnLlms,
    },
  });
}

async function renderGuarded(projectId: string): Promise<void> {
  useSelectedProjectStore.getState().setProject({ id: projectId, name: 'p' });
  const rootRoute = createRootRoute();
  const guarded = createRoute({
    getParentRoute: () => rootRoute,
    path: '/guarded',
    component: () => (
      <IntegrationProjectGuard>
        <p>guarded page</p>
      </IntegrationProjectGuard>
    ),
  });
  const models = createRoute({ getParentRoute: () => rootRoute, path: '/settings/model-configuration', component: () => <p>models page</p> });
  const router = createRouter({
    routeTree: rootRoute.addChildren([guarded, models]),
    history: createMemoryHistory({ initialEntries: ['/guarded'] }),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  await router.load();
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(http.get(SETTINGS_URL, () => HttpResponse.json({ public_project_id: '00000011-0000-4000-8001-000000000000' })));
});

afterEach(() => {
  vi.restoreAllMocks();
  resetGeneratedClient();
});

describe('IntegrationProjectGuard', () => {
  it('sends a person outside the public project to the model list when own LLMs are forbidden', async () => {
    mockConfig(false);
    await renderGuarded('00000099-0000-4000-8001-000000000000');
    expect(await screen.findByText('models page')).toBeInTheDocument();
  });

  it('lets a person in the SERVER public project through when own LLMs are forbidden', async () => {
    mockConfig(false);
    await renderGuarded('00000011-0000-4000-8001-000000000000');
    expect(await screen.findByText('guarded page')).toBeInTheDocument();
  });

  it('does not redirect when own LLMs are allowed', async () => {
    mockConfig(true);
    await renderGuarded('00000099-0000-4000-8001-000000000000');
    expect(await screen.findByText('guarded page')).toBeInTheDocument();
  });
});
