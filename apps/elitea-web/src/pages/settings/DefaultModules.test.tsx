/**
 * Settings › General › Default Modules (#3716). The section reads and writes
 * the caller's profile, so the only doubles are MSW handlers at that boundary.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getGetCurrentAuthorResponseMock } from '@/shared/api/generated/social/social.msw';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { DefaultModules } from './DefaultModules';

const BASE = '/api/v2';

let personalization: Record<string, unknown> = {};
let written: Record<string, unknown>[] = [];

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  personalization = { persona: 'concise', default_planner_enabled: true, default_internal_mcp_enabled: true };
  written = [];
  server.use(
    http.get(`${BASE}/social/author`, () => HttpResponse.json({ ...getGetCurrentAuthorResponseMock(), personalization })),
    http.put(`${BASE}/social/author`, async ({ request }) => {
      const body = (await request.json()) as Record<string, unknown>;
      written.push(body);
      personalization = body['personalization'] as Record<string, unknown>;
      return HttpResponse.json({ ok: true });
    }),
    http.get(`${BASE}/elitea_core/platform_settings/prompt_lib`, () =>
      HttpResponse.json({ mcp_enabled: true, mcp_in_menu_enabled: true }),
    ),
    http.get(`${BASE}/elitea_core/runtime_capabilities`, () =>
      HttpResponse.json({ worker: 'rust', internal_tools: { image_generation: false, swarm: false }, hidden_toolkit_types: [] }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

function mount(canEdit = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  renderWithTheme(
    <QueryClientProvider client={client}>
      <DefaultModules canEdit={canEdit} />
    </QueryClientProvider>,
  );
}

const askUserForChats = () => screen.getByLabelText('Ask User on by default for new chats');

describe('Settings › General › Default Modules (#3716)', () => {
  it('lists v1’s modules with a Chats and an Agents switch, in v1’s order', async () => {
    mount();
    await waitFor(() => expect(screen.getByTestId('default-module-internal_mcp')).toBeInTheDocument());
    const rows = within(screen.getByTestId('default-modules-table'))
      .getAllByTestId(/^default-module-[a-z_]+$/)
      .map((row) => row.getAttribute('data-testid'));
    expect(rows).toEqual([
      'default-module-image_generation',
      'default-module-web_search',
      'default-module-data_analysis',
      'default-module-internal_mcp',
      'default-module-ask_user',
      'default-module-planner',
      'default-module-pyodide',
      'default-module-swarm',
    ]);
    expect(screen.getByText('Chats')).toBeInTheDocument();
    expect(screen.getByText('Agents')).toBeInTheDocument();
    // No promise that these switches change what the Orchestrator has (issue 4109).
    expect(screen.getByText(/The Orchestrator always has Ask User and Python sandbox/)).toBeInTheDocument();
  });

  it('shows the stored defaults: a stored true is on, an absent key is off', async () => {
    mount();
    await waitFor(() => expect(screen.getByLabelText('Planner on by default for new chats')).toBeChecked());
    expect(screen.getByLabelText('Planner on by default for new agents')).not.toBeChecked();
    expect(askUserForChats()).not.toBeChecked();
    // The old Agent & Pipeline Builder switch's value is not carried over (it read on when absent and applied to nothing).
    expect(screen.getByLabelText('Agent & Pipeline Builder on by default for new chats')).not.toBeChecked();
  });

  it('switching Ask User on for chats writes it into the profile and keeps every other key', async () => {
    mount();
    await waitFor(() => expect(askUserForChats()).toBeEnabled());
    fireEvent.click(askUserForChats());
    await waitFor(() => expect(written).toHaveLength(1));
    expect(written[0]).toMatchObject({
      name: 'Example User',
      personalization: { persona: 'concise', default_planner_enabled: true, default_ask_user_enabled: true },
    });
    await waitFor(() => expect(askUserForChats()).toBeChecked());
  });

  it('writes the agents default under its own key', async () => {
    mount();
    const agents = () => screen.getByLabelText('Ask User on by default for new agents');
    await waitFor(() => expect(agents()).toBeEnabled());
    fireEvent.click(agents());
    await waitFor(() => expect(written).toHaveLength(1));
    expect(written[0]?.['personalization']).toMatchObject({ default_agent_ask_user_enabled: true });
  });

  it('a module the deployment cannot run is off and disabled, with the reason', async () => {
    personalization = { default_swarm_enabled: true };
    mount();
    await waitFor(() => expect(screen.getByText('No image model is configured for this deployment')).toBeInTheDocument());
    expect(screen.getByLabelText('Swarm Mode on by default for new chats')).not.toBeChecked();
    expect(screen.getByLabelText('Swarm Mode on by default for new chats')).toBeDisabled();
  });

  describe('Web search', () => {
    const capabilities = (webSearch: boolean | undefined) =>
      server.use(
        http.get(`${BASE}/elitea_core/runtime_capabilities`, () =>
          HttpResponse.json({
            worker: 'rust',
            internal_tools: { image_generation: false, swarm: false, ...(webSearch === undefined ? {} : { web_search: webSearch }) },
            hidden_toolkit_types: [],
          }),
        ),
      );

    it('is off for everyone by default and says that a search costs money and goes to an outside company', async () => {
      capabilities(true);
      mount();
      await waitFor(() => expect(screen.getByLabelText('Web search on by default for new chats')).toBeEnabled());
      expect(screen.getByLabelText('Web search on by default for new chats')).not.toBeChecked();
      expect(screen.getByLabelText('Web search on by default for new agents')).not.toBeChecked();
      expect(screen.getByText(/Each search costs money and sends its query to an outside company/)).toBeInTheDocument();
    });

    it('is disabled with the reason when no search provider is connected, and an answer that does not mention it is not a yes', async () => {
      for (const answer of [false, undefined]) {
        capabilities(answer);
        personalization = { default_web_search_enabled: true };
        mount();
        await waitFor(() => expect(screen.getAllByText('No search provider is connected').length).toBeGreaterThan(0));
        const chats = screen.getAllByLabelText('Web search on by default for new chats').at(-1);
        expect(chats).not.toBeChecked();
        expect(chats).toBeDisabled();
        cleanup();
      }
    });

    it('shows a stored true as on once a provider is connected, under v1’s keys', async () => {
      capabilities(true);
      personalization = { default_web_search_enabled: true, default_agent_web_search_enabled: true };
      mount();
      await waitFor(() => expect(screen.getByLabelText('Web search on by default for new chats')).toBeChecked());
      expect(screen.getByLabelText('Web search on by default for new agents')).toBeChecked();
    });

    it('writes its own keys when switched on', async () => {
      capabilities(true);
      mount();
      const chats = () => screen.getByLabelText('Web search on by default for new chats');
      await waitFor(() => expect(chats()).toBeEnabled());
      fireEvent.click(chats());
      await waitFor(() => expect(written).toHaveLength(1));
      expect(written[0]?.['personalization']).toMatchObject({ persona: 'concise', default_web_search_enabled: true });
    });
  });

  // #4104: the three modules the report had switched on, none of which this deployment can run. Settings must not
  // show them on while the chat's Modules menu shows them off: both read one answer (`useAvailableInternalTools`).
  it('shows a stored Image creation, Python sandbox and Swarm Mode default as off when the deployment cannot run them', async () => {
    personalization = { default_image_generation_enabled: true, default_pyodide_enabled: true, default_swarm_enabled: true };
    server.use(
      http.get(`${BASE}/elitea_core/runtime_capabilities`, () =>
        HttpResponse.json({
          worker: 'rust',
          internal_tools: { image_generation: false, pyodide: false, swarm: false },
          code_sandbox_languages: [],
          hidden_toolkit_types: [],
        }),
      ),
    );
    mount();
    await waitFor(() => expect(screen.getByText('No image model is configured for this deployment')).toBeInTheDocument());
    expect(screen.getByText('No code sandbox is configured for this deployment')).toBeInTheDocument();
    for (const title of ['Image creation', 'Python sandbox', 'Swarm Mode']) {
      const chats = screen.getByLabelText(`${title} on by default for new chats`);
      expect(chats, title).not.toBeChecked();
      expect(chats, title).toBeDisabled();
    }
  });

  it('is read-only without projectContext.edit', async () => {
    mount(false);
    await waitFor(() => expect(screen.getByLabelText('Planner on by default for new chats')).toBeChecked());
    expect(askUserForChats()).toBeDisabled();
  });
});

describe('a failed save', () => {
  it('says the default was not saved and leaves the switch where it was', async () => {
    server.use(http.put(`${BASE}/social/author`, () => HttpResponse.json({ error: 'boom' }, { status: 500 })));
    mount();
    await waitFor(() => expect(askUserForChats()).toBeEnabled());
    fireEvent.click(askUserForChats());
    expect(await screen.findByText('The default was not saved. Try again.')).toBeInTheDocument();
    await waitFor(() => expect(askUserForChats()).toBeEnabled());
    expect(askUserForChats()).not.toBeChecked();
  });
});
