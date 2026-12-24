/**
 * The Skills and Integration guards (PERM-058/059), now components that follow
 * the server's public project (#3962) and wait for its answer.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import * as runtimeConfig from '@/shared/config';
import { server } from '@/test/setup';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import { IntegrationProjectGuard, SkillsPublicProjectGuard } from './PublicProjectGuards';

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

async function renderGuarded(guard: 'skills' | 'integration', projectId: string): Promise<void> {
  useSelectedProjectStore.getState().setProject({ id: projectId, name: 'p' });
  const Guard = guard === 'skills' ? SkillsPublicProjectGuard : IntegrationProjectGuard;
  const rootRoute = createRootRoute();
  const guarded = createRoute({ getParentRoute: () => rootRoute, path: '/guarded', component: () => <Guard><p>guarded page</p></Guard> });
  const chat = createRoute({ getParentRoute: () => rootRoute, path: '/chat', component: () => <p>chat page</p> });
  const models = createRoute({ getParentRoute: () => rootRoute, path: '/settings/model-configuration', component: () => <p>models page</p> });
  const router = createRouter({
    routeTree: rootRoute.addChildren([guarded, chat, models]),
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

describe('SkillsPublicProjectGuard', () => {
  beforeEach(() => mockConfig(true));

  it('sends a person in the SERVER public project (not the image one) to /chat', async () => {
    await renderGuarded('skills', '00000011-0000-4000-8001-000000000000');
    expect(await screen.findByText('chat page')).toBeInTheDocument();
  });

  it('keeps a person in the image-public project, which the server says is private', async () => {
    await renderGuarded('skills', '00000099-0000-4000-8001-000000000000');
    expect(await screen.findByText('guarded page')).toBeInTheDocument();
  });

  it('draws nothing and does not redirect until the server has answered', async () => {
    let answer: (() => void) | undefined;
    server.use(
      http.get(SETTINGS_URL, async () => {
        await new Promise<void>((resolve) => {
          answer = resolve;
        });
        return HttpResponse.json({ public_project_id: '00000011-0000-4000-8001-000000000000' });
      }),
    );
    await renderGuarded('skills', '00000011-0000-4000-8001-000000000000');
    expect(screen.queryByText('guarded page')).not.toBeInTheDocument();
    expect(screen.queryByText('chat page')).not.toBeInTheDocument();
    await waitFor(() => {
      expect(answer).toBeDefined();
    });
    answer?.();
    expect(await screen.findByText('chat page')).toBeInTheDocument();
  });
});

describe('IntegrationProjectGuard', () => {
  it('sends a person outside the public project to the model list when own LLMs are forbidden', async () => {
    mockConfig(false);
    await renderGuarded('integration', '00000099-0000-4000-8001-000000000000');
    expect(await screen.findByText('models page')).toBeInTheDocument();
  });

  it('lets a person in the SERVER public project through when own LLMs are forbidden', async () => {
    mockConfig(false);
    await renderGuarded('integration', '00000011-0000-4000-8001-000000000000');
    expect(await screen.findByText('guarded page')).toBeInTheDocument();
  });

  it('does not redirect when own LLMs are allowed', async () => {
    mockConfig(true);
    await renderGuarded('integration', '00000099-0000-4000-8001-000000000000');
    expect(await screen.findByText('guarded page')).toBeInTheDocument();
  });
});
