/**
 * The "Search and web providers" panel (#4199).
 *
 * What is pinned is the order an operator meets: a provider switched on with no
 * key says so and is not offered as the default; a key is set through the
 * dangerous-action dialog and then tested; and the key is on the wire once,
 * never on screen, and never in an answer.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { renderAdminRoute } from './__tests__/testRouter';
import { WebProvidersPanel } from './WebProvidersPanel';

interface ProviderState {
  type: string;
  provider_id: string;
  label: string;
  per_project_only: boolean;
  keyless: boolean;
  key_set: boolean;
  sealed: boolean;
  status_ok: boolean;
}

const KEY = 'tvly-do-not-render-0001';

function provider(type: string, providerId: string, label: string, extra: Partial<ProviderState> = {}): ProviderState {
  return {
    type,
    provider_id: providerId,
    label,
    per_project_only: false,
    keyless: false,
    key_set: false,
    sealed: false,
    status_ok: false,
    ...extra,
  };
}

interface Stack {
  providers: ProviderState[];
  enabled: string[];
  defaultProvider: string;
  sectionLevel: 'read' | 'write';
  keyWrites: Record<string, unknown>[];
  policyWrites: Record<string, unknown>[];
  testAnswer: { status: number; body: Record<string, unknown> };
}

/** The admin API this panel talks to, as a small mutable stack. */
function useStack(overrides: Partial<Stack> = {}): Stack {
  const stack: Stack = {
    providers: [
      provider('tavily', 'tavily', 'Tavily'),
      provider('firecrawl', 'firecrawl', 'Firecrawl'),
      provider('brave_search', 'brave', 'Brave Search'),
      provider('duckduckgo_instant', 'ddg_instant', 'DuckDuckGo instant answers', { keyless: true }),
      provider('shodan', 'shodan', 'Shodan', { per_project_only: true }),
    ],
    enabled: [],
    defaultProvider: '',
    sectionLevel: 'write',
    keyWrites: [],
    policyWrites: [],
    testAnswer: { status: 200, body: { success: true, reason: 'ok', message: 'The key works.' } },
    ...overrides,
  };
  server.use(
    http.get('*/admin/web-providers', () =>
      HttpResponse.json({
        items: stack.providers,
        total: stack.providers.length,
        public_project_id: '00000001-0000-4000-8001-000000000000',
      }),
    ),
    http.put('*/admin/web-providers/:type', async ({ request, params }) => {
      const body = (await request.json()) as Record<string, unknown>;
      stack.keyWrites.push(body);
      const row = stack.providers.find((candidate) => candidate.type === params['type']);
      if (row !== undefined) Object.assign(row, { key_set: true, sealed: true, status_ok: true });
      return HttpResponse.json(row, { status: 201 });
    }),
    http.post('*/admin/web-providers/:type/test', () =>
      HttpResponse.json(stack.testAnswer.body, { status: stack.testAnswer.status }),
    ),
    http.get('*/admin/plugin_config_schemas/administration', () =>
      HttpResponse.json({
        sections: [{ id: 'web_search', title: 'Web Search', level: stack.sectionLevel, fields: [] }],
      }),
    ),
    http.get('*/admin/plugin_config_values/administration/web_search', () =>
      HttpResponse.json({
        values: { enabled_providers: stack.enabled, default_search_provider: stack.defaultProvider },
      }),
    ),
    http.put('*/admin/plugin_config_values/administration/web_search', async ({ request }) => {
      const body = (await request.json()) as { values: Record<string, unknown> };
      stack.policyWrites.push(body.values);
      if (Array.isArray(body.values['enabled_providers'])) stack.enabled = body.values['enabled_providers'] as string[];
      if (typeof body.values['default_search_provider'] === 'string') {
        stack.defaultProvider = body.values['default_search_provider'];
      }
      return HttpResponse.json({ values: body.values });
    }),
  );
  return stack;
}

/**
 * The panel under a one-route router: its price links are router links, which
 * need a router to render, and no navigation is exercised here.
 */
function renderPanel(): void {
  const router = createRouter({
    routeTree: createRootRoute({ component: WebProvidersPanel }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  renderAdminRoute(<RouterProvider router={router} />);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
});

afterEach(() => {
  resetGeneratedClient();
});

async function defaultOptions(): Promise<string[]> {
  await userEvent.click(await screen.findByRole('combobox', { name: 'Default search provider' }));
  const listbox = await screen.findByRole('listbox');
  const names = within(listbox)
    .getAllByRole('option')
    .map((option) => option.textContent ?? '');
  await userEvent.keyboard('{Escape}');
  return names;
}

describe('WebProvidersPanel', () => {
  it('lists every provider and marks Shodan as a per-project key only', async () => {
    useStack();
    renderPanel();

    expect(await screen.findByTestId('web-provider-row-tavily')).toHaveTextContent('Tavily');
    expect(screen.getByTestId('web-provider-row-duckduckgo_instant')).toHaveTextContent('No key needed');
    const shodan = screen.getByTestId('web-provider-row-shodan');
    expect(within(shodan).getByTestId('web-provider-per-project')).toHaveTextContent('Per-project key only');
    // No key can be set for it, and no price link: nothing is billed through a shared key.
    expect(screen.queryByTestId('web-provider-set-shodan')).toBeNull();
    expect(screen.queryByTestId('web-provider-prices-shodan')).toBeNull();
    expect(screen.getByTestId('web-provider-prices-tavily')).toBeVisible();
  });

  it('shows "No key" for an enabled provider and leaves it out of the default dropdown', async () => {
    const stack = useStack();
    renderPanel();

    await userEvent.click(await screen.findByRole('switch', { name: 'Enable Tavily' }));

    await waitFor(() => expect(stack.policyWrites).toEqual([{ enabled_providers: ['tavily'] }]));
    await waitFor(() => expect(screen.getByRole('switch', { name: 'Enable Tavily' })).toBeChecked());
    expect(screen.getByTestId('web-provider-status-tavily')).toHaveTextContent('No key');
    // Enabled without a key resolves for nobody, so it cannot be the default.
    expect(await defaultOptions()).toEqual(['None']);
  });

  it('sets a key behind the reason dialog, tests it, and offers the provider as the default', async () => {
    const stack = useStack({ enabled: ['tavily'] });
    renderPanel();
    const user = userEvent.setup();

    await user.click(await screen.findByTestId('web-provider-set-tavily'));
    await user.type(screen.getByTestId('web-provider-key-input'), KEY);
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await confirmDangerousAction(user, 'Tavily');

    await waitFor(() => expect(stack.keyWrites).toHaveLength(1));
    expect(stack.keyWrites[0]).toMatchObject({ api_key: KEY, reason_code: 'incident', reason: 'ticket 42' });

    await waitFor(() => expect(screen.getByTestId('web-provider-status-tavily')).toHaveTextContent('Key set'));
    // The key was on the wire once and is nowhere on the page now.
    expect(document.body.textContent).not.toContain(KEY);
    expect(screen.queryByTestId('web-provider-key-input')).toBeNull();

    await user.click(screen.getByTestId('web-provider-test-tavily'));
    expect(await screen.findByTestId('web-provider-test-result-tavily')).toHaveTextContent('The key works.');

    expect(await defaultOptions()).toEqual(['None', 'Tavily']);
  });

  it('says why a test failed in the server’s own words and keeps the key status', async () => {
    useStack({
      providers: [provider('tavily', 'tavily', 'Tavily', { key_set: true, sealed: true, status_ok: true })],
      testAnswer: {
        status: 400,
        body: { success: false, reason: 'auth_failed', message: 'The provider refused this key.' },
      },
    });
    renderPanel();

    await userEvent.click(await screen.findByTestId('web-provider-test-tavily'));

    expect(await screen.findByTestId('web-provider-test-result-tavily')).toHaveTextContent(
      'The provider refused this key.',
    );
    expect(screen.getByTestId('web-provider-status-tavily')).toHaveTextContent('Key set');
  });

  it('switching a default provider off clears the default in the same write', async () => {
    const stack = useStack({
      providers: [provider('tavily', 'tavily', 'Tavily', { key_set: true, sealed: true, status_ok: true })],
      enabled: ['tavily'],
      defaultProvider: 'tavily',
    });
    renderPanel();

    await userEvent.click(await screen.findByRole('switch', { name: 'Enable Tavily' }));

    await waitFor(() => expect(stack.policyWrites).toEqual([{ enabled_providers: [], default_search_provider: '' }]));
  });

  it('reports a key stored outside the vault as a finding', async () => {
    useStack({
      providers: [provider('tavily', 'tavily', 'Tavily', { key_set: true, sealed: false, status_ok: true })],
    });
    renderPanel();

    expect(await screen.findByTestId('web-provider-status-tavily')).toHaveTextContent('Key set, not sealed');
  });

  it('keeps every switch off until the saved policy is read back, so a second toggle cannot overwrite the first', async () => {
    const stack = useStack();
    renderPanel();
    const tavily = await screen.findByRole('switch', { name: 'Enable Tavily' });
    const firecrawl = screen.getByRole('switch', { name: 'Enable Firecrawl' });
    await waitFor(() => expect(tavily).toBeEnabled());

    // Hold the read that follows the first save: the window in which a second
    // toggle would be built from the list the first one started from.
    let release: () => void = () => undefined;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    server.use(
      http.get('*/admin/plugin_config_values/administration/web_search', async () => {
        await held;
        return HttpResponse.json({
          values: { enabled_providers: stack.enabled, default_search_provider: stack.defaultProvider },
        });
      }),
    );

    await userEvent.click(tavily);
    await waitFor(() => expect(stack.policyWrites).toHaveLength(1));
    expect(firecrawl).toBeDisabled();
    expect(tavily).toBeDisabled();

    release();
    await waitFor(() => expect(firecrawl).toBeEnabled());
    await userEvent.click(firecrawl);
    await waitFor(() => expect(stack.policyWrites).toHaveLength(2));
    expect(stack.policyWrites[1]).toEqual({ enabled_providers: ['tavily', 'firecrawl'] });
  });

  it('says a sealed key that was not admitted is not admitted', async () => {
    useStack({
      providers: [provider('tavily', 'tavily', 'Tavily', { key_set: true, sealed: true, status_ok: false })],
    });
    renderPanel();

    expect(await screen.findByTestId('web-provider-status-tavily')).toHaveTextContent('Key set, not admitted');
  });

  it('shows the switches read only when the Web Search policy is read level', async () => {
    useStack({ sectionLevel: 'read' });
    renderPanel();

    expect(await screen.findByTestId('web-providers-policy-read-only')).toBeVisible();
    expect(await screen.findByRole('switch', { name: 'Enable Tavily' })).toBeDisabled();
    // Setting a key is another permission, so it stays available.
    expect(screen.getByTestId('web-provider-set-tavily')).toBeEnabled();
  });

  it('does not claim every provider has no key when the read failed', async () => {
    useStack();
    server.use(http.get('*/admin/web-providers', () => HttpResponse.json({ error: 'access_denied' }, { status: 403 })));
    renderPanel();

    expect(await screen.findByTestId('web-providers-table-error')).toBeVisible();
    expect(screen.queryByTestId('web-provider-row-tavily')).toBeNull();
  });
});
