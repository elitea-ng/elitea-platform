import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Outlet, RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { getGetPlatformSettingsMockHandler, getGetPlatformSettingsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getListToolkitInstancesMockHandler } from '@/shared/api/generated/toolkits/toolkits.msw';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { announceToolkitDeleted } from './lib/toolkitDeletedNotice';
import { Toolkits } from './Toolkits';

// The MCPs list's own actions (issues 3956, 3957, 3958): the type a card
// reads as, the caller's pins first, and the "deleted" confirmation the
// detail page hands over when it comes back to the list.

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const MCP_FOLDERS = '/api/v2/elitea_core/entity_folders/prompt_lib/project-1/mcp';

function mcp(id: string, name: string) {
  return { id, type: 'mcp', name, description: '', settings: { url: 'https://example.test/mcp' }, meta: {}, created_at: '2026-01-01T00:00:00Z', author_id: '00000001-0000-4000-8001-000000000000' };
}

function renderMcps(content: ReactElement) {
  const root = createRootRoute({ component: () => <Outlet /> });
  const tab = createRoute({ getParentRoute: () => root, path: '/mcps/$tab', component: () => content });
  const create = createRoute({ getParentRoute: () => root, path: '/mcps/create' });
  const router = createRouter({
    routeTree: root.addChildren([tab, create]),
    history: createMemoryHistory({ initialEntries: ['/mcps/all'] }),
    context: { auth: { getSelectedProjectId: () => 'project-1' } },
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  return {
    router,
    ...render(
      <QueryClientProvider client={client}>
        <ThemeProvider
          theme={theme}
          defaultMode={DEFAULT_COLOR_SCHEME}
        >
          <RouterProvider router={router} />
        </ThemeProvider>
      </QueryClientProvider>,
    ),
  };
}

function cardNames(): string[] {
  return screen.getAllByTestId('toolkit-card').map((card) => within(card).getByText(/^(Alpha|Beta|Gamma)$/).textContent ?? '');
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    getGetPlatformSettingsMockHandler(getGetPlatformSettingsResponseMock({ mcp_enabled: true, mcp_in_menu_enabled: true })),
    // Newest first, as the server sends them.
    getListToolkitInstancesMockHandler({ rows: [mcp('00000011-0000-4000-8001-000000000000', 'Alpha'), mcp('00000012-0000-4000-8001-000000000000', 'Beta'), mcp('00000013-0000-4000-8001-000000000000', 'Gamma')], total: 3 }),
  );
});
afterEach(() => {
  resetGeneratedClient();
});

describe('Toolkits as the MCPs list', () => {
  it('reads an MCP stored as type "mcp" as Remote on its card, not as "mcp" (issue 3956)', async () => {
    server.use(http.get(MCP_FOLDERS, () => HttpResponse.json({ items: [], pinned_ids: [] })));
    renderMcps(<Toolkits isMCP />);
    await waitFor(() => expect(screen.getAllByTestId('toolkit-card')).toHaveLength(3));
    for (const card of screen.getAllByTestId('toolkit-card')) {
      expect(within(card).getAllByText('Remote').length).toBeGreaterThan(0);
      expect(within(card).queryByText('mcp')).not.toBeInTheDocument();
    }
  });

  it('puts the MCPs the caller pinned first and keeps the rest in the order served (issue 3957)', async () => {
    server.use(http.get(MCP_FOLDERS, () => HttpResponse.json({ items: [], pinned_ids: ['00000013-0000-4000-8001-000000000000'] })));
    renderMcps(<Toolkits isMCP />);
    await waitFor(() => expect(cardNames()).toEqual(['Gamma', 'Alpha', 'Beta']));
  });

  it('keeps the served order when nothing is pinned', async () => {
    server.use(http.get(MCP_FOLDERS, () => HttpResponse.json({ items: [], pinned_ids: [] })));
    renderMcps(<Toolkits isMCP />);
    await waitFor(() => expect(screen.getAllByTestId('toolkit-card')).toHaveLength(3));
    expect(cardNames()).toEqual(['Alpha', 'Beta', 'Gamma']);
  });

  it('says the MCP was deleted when the detail page comes back after a delete, once, and the message closes (issue 3958)', async () => {
    server.use(http.get(MCP_FOLDERS, () => HttpResponse.json({ items: [], pinned_ids: [] })));
    announceToolkitDeleted('Ctx7', true);
    const first = renderMcps(<Toolkits isMCP />);
    const notice = await screen.findByTestId('toolkit-deleted-notice');
    expect(notice).toHaveTextContent('The MCP "Ctx7" has been deleted.');
    await userEvent.click(within(notice).getByRole('button', { name: /close/i }));
    await waitFor(() => expect(screen.queryByTestId('toolkit-deleted-notice')).not.toBeInTheDocument());

    // Back to the list later, or a reload, does not say it again.
    first.unmount();
    renderMcps(<Toolkits isMCP />);
    await waitFor(() => expect(screen.getAllByTestId('toolkit-card')).toHaveLength(3));
    expect(screen.queryByTestId('toolkit-deleted-notice')).not.toBeInTheDocument();
  });
});
