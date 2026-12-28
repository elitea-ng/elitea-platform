import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetPlatformSettingsMockHandler } from '@/shared/api/generated/admin/admin.msw';
import {
  getGetApplicationMockHandler,
  getListApplicationsMockHandler,
  getListDelegationGrantsMockHandler,
  getPreviewDelegationGrantMockHandler,
  getUpdateApplicationRelationMockHandler,
} from '@/shared/api/generated/applications/applications.msw';
import type { Application } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getListToolkitInstancesMockHandler } from '@/shared/api/generated/toolkits/toolkits.msw';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { ToolMenu } from './ToolMenu';

/**
 * The + Agent and + Pipeline lists after a pick (issue 3426) and a Swarm Mode
 * agent in the + Agent list (issue 3425). The attaches here bring nothing to
 * review, so no review dialog opens: the list itself has to close.
 */
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function row(id: string, name: string, extra: Partial<Application> = {}): Application {
  return { id, name, owner_id: 'user-1', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z', is_forked: false, meta: {}, has_interrupt: false, tags: [], ...extra };
}

const AGENTS = [row('7', 'Other Bot'), row('8', 'Swarm Bot', { has_swarm: true })];
const PIPELINES = [row('9', 'Summarizer Flow', { agent_type: 'pipeline' })];

function detail(id: string, name: string) {
  return {
    id,
    name,
    description: '',
    icon: '',
    owner_id: 'user-1',
    created_at: '2026-01-01T00:00:00Z',
    versions: [],
    version_details: { id: `${id}00`, application_id: id, name: 'base', status: 'draft', tools: [], meta: {} },
  };
}

interface Calls {
  relations: number;
}

function serve(options: { readonly refuse?: boolean } = {}): Calls {
  const calls: Calls = { relations: 0 };
  server.use(
    getGetPlatformSettingsMockHandler({ chat_enabled: true, applications_enabled: true, skills_enabled: true, toolkits_enabled: true, datasources_enabled: true, pipelines_enabled: true, publishing_enabled: true, moderation_enabled: true, mcp_enabled: false, support_chat_enabled: true }),
    getListToolkitInstancesMockHandler({ rows: [], total: 0 }),
    getGetApplicationMockHandler((info) => {
      const id = String(info.params['applicationId']);
      const named = [...AGENTS, ...PIPELINES].find((candidate) => candidate.id === id);
      return detail(id, named?.name ?? 'Helper Bot');
    }),
    getListApplicationsMockHandler((info) => {
      const kind = new URL(info.request.url).searchParams.get('agents_type');
      const rows = kind === 'pipeline' ? PIPELINES : AGENTS;
      return { rows, total: rows.length, page: 0, page_size: 20, total_pages: 1 };
    }),
    getPreviewDelegationGrantMockHandler({
      callee_application_id: '00000007-0000-4000-8001-000000000000',
      callee_version_id: '00000700-0000-4000-8001-000000000000',
      callee_name: 'Other Bot',
      digest: 'abc',
      items: [],
      approvable: [],
      withheld: [],
      closure: [],
      governed: false,
    }),
    getListDelegationGrantsMockHandler({ grants: [] }),
    options.refuse === true
      ? http.patch('*/elitea_core/application_relation/prompt_lib/:projectId/:appId/:versionId', () => {
          calls.relations += 1;
          return HttpResponse.json({ error: 'the selected agent version does not exist' }, { status: 400 });
        })
      : getUpdateApplicationRelationMockHandler(() => {
          calls.relations += 1;
          return { application_id: '00000042-0000-4000-8001-000000000000', version_id: '00004200-0000-4000-8001-000000000000', has_relation: true };
        }),
  );
  return calls;
}

function renderMenu(onToolsChanged: () => void) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  function Root() {
    return (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider
          theme={theme}
          defaultMode={DEFAULT_COLOR_SCHEME}
        >
          <ToolMenu
            applicationId={'00000042-0000-4000-8001-000000000000'}
            onToolsChanged={onToolsChanged}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
  }
  const router = createRouter({
    routeTree: createRootRoute({ component: Root }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => 'proj-1' } },
  });
  render(<RouterProvider router={router} />);
}

async function openList(label: 'Agent' | 'Pipeline') {
  await waitFor(() => expect(screen.getByRole('button', { name: label })).not.toBeDisabled());
  fireEvent.click(screen.getByRole('button', { name: label }));
}

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('ToolMenu lists after a pick (issue 3426)', () => {
  it('closes the + Pipeline list once the pipeline is attached', async () => {
    const calls = serve();
    let changed = 0;
    renderMenu(() => (changed += 1));

    await openList('Pipeline');
    fireEvent.click(await screen.findByText('Summarizer Flow'));

    await waitFor(() => expect(changed).toBe(1));
    expect(calls.relations).toBe(1);
    await waitFor(() => expect(screen.queryByPlaceholderText('Search pipelines...')).not.toBeInTheDocument());
  });

  it('closes the + Agent list once an agent with nothing to review is attached', async () => {
    const calls = serve();
    let changed = 0;
    renderMenu(() => (changed += 1));

    await openList('Agent');
    fireEvent.click(await screen.findByText('Other Bot'));

    await waitFor(() => expect(changed).toBe(1));
    expect(calls.relations).toBe(1);
    await waitFor(() => expect(screen.queryByPlaceholderText('Search agents...')).not.toBeInTheDocument());
  });

  it('closes the list and says why when the attach is refused', async () => {
    const calls = serve({ refuse: true });
    renderMenu(() => undefined);

    await openList('Pipeline');
    fireEvent.click(await screen.findByText('Summarizer Flow'));

    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(calls.relations).toBe(1);
    await waitFor(() => expect(screen.queryByPlaceholderText('Search pipelines...')).not.toBeInTheDocument());
  });
});

describe('ToolMenu Swarm Mode agents (issue 3425)', () => {
  it('lists a Swarm Mode agent disabled with the reason, and a click attaches nothing', async () => {
    const calls = serve();
    renderMenu(() => undefined);
    const user = userEvent.setup();

    await openList('Agent');
    const disabled = await screen.findByTestId('tool-menu-row-disabled-8');
    expect(disabled).toHaveAttribute('aria-disabled', 'true');
    expect(disabled).toHaveTextContent('Swarm Bot');
    // The row's own secondary line gives the reason, not the agent's description.
    expect(disabled).toHaveTextContent('has Swarm Mode enabled and cannot be added as a tool');

    await user.hover(disabled.parentElement as HTMLElement);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      '"Swarm Bot" has Swarm Mode enabled and cannot be added as a tool. Swarm agents are only supported in direct chat.',
    );

    fireEvent.click(disabled);
    expect(calls.relations).toBe(0);
    // The other agent stays selectable.
    expect(screen.queryByTestId('tool-menu-row-disabled-00000007-0000-4000-8001-000000000000')).not.toBeInTheDocument();
    expect(screen.getByText('Other Bot').closest('li')).not.toHaveAttribute('aria-disabled', 'true');
  });
});
