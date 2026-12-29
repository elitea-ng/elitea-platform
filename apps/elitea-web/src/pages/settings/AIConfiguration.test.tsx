/**
 * AI Providers, mounted whole: providers with their models, the defaults, the
 * reasons a row cannot be changed, the empty and failed states, and the
 * dialogs that add and remove. A part with no mount is the recurring failure
 * on this surface, and the parts' own tests cannot see it.
 */
import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetConfigForTests } from '@/shared/config/get-config';
import { PERMISSIONS } from '@/shared/lib/permissions';

import { server } from '../../test/setup';

import { AIConfiguration } from './AIConfiguration';

const BASE = '/api/v2';
const PROJECT_ID = '00000001-0000-4000-8001-000000000000';
const PUBLIC_ID = '00000099-0000-4000-8001-000000000000';
const globals = globalThis as unknown as Record<string, unknown>;

const MODEL_CATALOGUE = {
  total: 1,
  items: [{ name: 'gpt-4o', display_name: 'GPT-4o', project_id: PROJECT_ID, shared: false, default: true, supports_vision: true }],
  default_model_name: 'gpt-4o',
  default_model_project_id: PROJECT_ID,
};

const PROVIDER = {
  id: 'p-1',
  project_id: PROJECT_ID,
  elitea_title: 'main_openai',
  label: 'main_openai',
  type: 'open_ai',
  section: 'ai_credentials',
  shared: false,
  status_ok: true,
  data: { api_base: 'https://api.example.test/v1' },
};

const MODEL = {
  id: 'm-1',
  project_id: PROJECT_ID,
  elitea_title: 'gpt4o_row',
  label: 'gpt-4o',
  type: 'llm_model',
  section: 'llm',
  shared: false,
  status_ok: true,
  data: { name: 'gpt-4o', ai_credentials: { elitea_title: 'main_openai', private: false } },
};

function mockBackend(options: { canEdit?: boolean; rows?: Record<string, unknown[]>; failList?: number; permissionsAfter?: Promise<void>; onList?: () => void; ownModels?: boolean } = {}): void {
  const rows = options.rows ?? { ai_credentials: [PROVIDER], llm: [MODEL] };
  server.use(
    http.get(`${BASE}/configurations/models/${PROJECT_ID}`, ({ request }) =>
      HttpResponse.json(new URL(request.url).searchParams.get('section') === 'llm' ? MODEL_CATALOGUE : { total: 0, items: [] }),
    ),
    http.get(`${BASE}/configurations/configurations/${PROJECT_ID}`, ({ request }) => {
      if (options.failList !== undefined) return HttpResponse.json({ message: 'down' }, { status: options.failList });
      const section = new URL(request.url).searchParams.get('section') ?? '';
      const items = rows[section] ?? [];
      options.onList?.();
      return HttpResponse.json({ total: items.length, items });
    }),
    // Stated here: the generated default answers this one at random, and the page offers "Add" by it.
    http.get(`${BASE}/elitea_core/runtime_capabilities`, () => HttpResponse.json({ allow_project_own_llms: options.ownModels ?? true })),
    http.get(`${BASE}/auth/permissions/prompt_lib/${PROJECT_ID}`, async () => {
      await options.permissionsAfter;
      return HttpResponse.json(options.canEdit === false ? [] : [{ name: PERMISSIONS.configuration.update, enabled: true }]);
    }),
  );
}

function renderPage(): void {
  globals['elitea_ui_config'] = {
    vite_server_url: 'https://elitea.example.test/api/v2',
    vite_base_uri: '/',
    vite_public_project_id: PUBLIC_ID,
  };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: BASE });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  const rootRoute = createRootRoute({
    component: () => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)} defaultMode={DEFAULT_COLOR_SCHEME}>
          <CssBaseline />
          <AIConfiguration projectId={PROJECT_ID} />
        </ThemeProvider>
      </QueryClientProvider>
    ),
  });
  render(<RouterProvider router={createRouter({ routeTree: rootRoute, history: createMemoryHistory({ initialEntries: ['/'] }) })} />);
}

afterEach(() => {
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
});

describe('AI Providers', () => {
  it('lists a provider with its model under it, and the defaults above', async () => {
    mockBackend();
    renderPage();

    const provider = await screen.findByTestId('provider-p-1');
    expect(within(provider).getByText('main_openai')).toBeInTheDocument();
    expect(await screen.findByTestId('ai-providers-defaults')).toBeInTheDocument();
    expect(screen.queryByRole('tab')).not.toBeInTheDocument();
    expect(screen.queryByTestId('ai-providers-read-only')).not.toBeInTheDocument();
    // A person who can add does not see the request: the primary button is the way.
    expect(screen.queryByRole('button', { name: 'Request a model connection' })).not.toBeInTheDocument();
  });

  it('says nothing about what the caller may do before the server has answered', async () => {
    let answer: () => void = () => undefined;
    const held = new Promise<void>((resolve) => {
      answer = resolve;
    });
    let listed = false;
    mockBackend({ permissionsAfter: held, onList: () => (listed = true) });
    renderPage();

    await waitFor(() => expect(listed).toBe(true));
    expect(await screen.findByText('AI Providers')).toBeInTheDocument();
    expect(screen.queryByTestId('ai-providers-read-only')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Request a model connection' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('add-open')).not.toBeInTheDocument();

    answer();
    expect(await screen.findByTestId('add-open')).toBeInTheDocument();
    expect(await screen.findByTestId('provider-p-1')).toBeInTheDocument();
    expect(screen.queryByTestId('ai-providers-read-only')).not.toBeInTheDocument();
  });

  it('names the kinds with no model in one line instead of drawing empty fields', async () => {
    mockBackend();
    renderPage();

    expect(await screen.findByTestId('default-llm')).toBeInTheDocument();
    expect(screen.queryByTestId('default-embedding')).not.toBeInTheDocument();
    expect(screen.getByTestId('defaults-missing')).toHaveTextContent(/Not set up yet:.*Embeddings.*Image generation/);
    expect(screen.getByTestId('defaults-add-model')).toBeInTheDocument();
  });

  it('does not call a provider ready that nobody has checked', async () => {
    mockBackend();
    renderPage();

    const provider = await screen.findByTestId('provider-p-1');
    expect(within(screen.getByTestId('model-status-p-1')).getByText('Not checked yet')).toBeInTheDocument();
    expect(within(provider).queryByText('Ready')).not.toBeInTheDocument();
  });

  it('links to General for how to call the project, instead of hosting the samples', async () => {
    mockBackend();
    renderPage();

    const link = await screen.findByTestId('how-to-call');
    expect(link).toHaveAttribute('href', expect.stringContaining('/settings/project-general'));
    expect(link.getAttribute('href')).toContain('#connection');
  });

  it('says why nothing can be changed when the caller may not edit', async () => {
    mockBackend({ canEdit: false });
    renderPage();

    expect(await screen.findByTestId('ai-providers-read-only')).toHaveTextContent(/right to edit/i);
    expect(screen.queryByTestId('add-open')).not.toBeInTheDocument();
    expect(screen.queryByTestId('check-connections')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Request a model connection' })).toBeInTheDocument();
    for (const prefix of ['model-edit-', 'model-remove-', 'model-default-', 'provider-edit-', 'provider-remove-', 'provider-add-model-', 'configuration-revalidate-']) {
      expect(document.querySelector(`[data-testid^="${prefix}"]`), prefix).toBeNull();
    }
  });

  it('offers the request instead of "Add" when the deployment keeps models at the platform level', async () => {
    mockBackend({ ownModels: false });
    renderPage();

    expect(await screen.findByTestId('ai-providers-platform-level')).toHaveTextContent(/platform level/i);
    expect(screen.getByRole('button', { name: 'Request a model connection' })).toBeInTheDocument();
    expect(screen.queryByTestId('add-open')).not.toBeInTheDocument();
    expect(screen.queryByTestId('ai-providers-read-only')).not.toBeInTheDocument();
  });

  it('shows a first-run state with a way to connect a provider when the project has none', async () => {
    mockBackend({ rows: {} });
    renderPage();

    expect(await screen.findByTestId('ai-providers-empty')).toBeInTheDocument();
    expect(screen.getByTestId('empty-add')).toBeEnabled();
    expect(screen.queryByTestId('ai-providers-defaults')).not.toBeInTheDocument();
  });

  it('says the list could not be loaded, with a way to try again, and does not call it empty', async () => {
    mockBackend({ failList: 500 });
    renderPage();

    const alert = await screen.findByTestId('ai-providers-error');
    expect(within(alert).getByRole('button', { name: 'Try again' })).toBeInTheDocument();
    expect(screen.queryByTestId('ai-providers-empty')).not.toBeInTheDocument();
  });

  it('tells a person who may not read the configurations so, without a retry', async () => {
    mockBackend({ failList: 403 });
    renderPage();

    const alert = await screen.findByTestId('ai-providers-error');
    expect(alert).toHaveTextContent(/permission/i);
    expect(within(alert).queryByRole('button')).not.toBeInTheDocument();
  });

  it('asks what to add', async () => {
    mockBackend();
    renderPage();
    const user = userEvent.setup();

    await user.click(await screen.findByTestId('add-open'));
    expect(await screen.findByTestId('add-dialog', undefined, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getByTestId('add-choice-provider')).toBeInTheDocument();
  });

  it('asks what a removal takes with it before removing', async () => {
    mockBackend();
    renderPage();
    const user = userEvent.setup();

    await user.click(await screen.findByTestId('provider-remove-p-1'));
    expect(await screen.findByTestId('remove-impact', undefined, { timeout: 5000 })).toBeInTheDocument();
  });

  it('finds nothing and says so when the search matches no provider or model', async () => {
    mockBackend();
    renderPage();
    const user = userEvent.setup();

    await user.type(await screen.findByLabelText('Search providers and models'), 'zzz-no-such');
    expect(await screen.findByTestId('ai-providers-no-match')).toBeInTheDocument();
  });
});
