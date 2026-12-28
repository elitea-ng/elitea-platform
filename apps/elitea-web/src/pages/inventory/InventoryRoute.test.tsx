/**
 * The Inventory page under a real router (issues 3971, 3972): the toolkit in
 * the path, the view in the URL, and the workspace between them.
 *
 * The workspace and its slices are tested without a router; what only the
 * page can get wrong is the join. These tests mount the page the way
 * `routes/_shell/inventory.$toolkitId.tsx` does — the same search validator,
 * `useInventoryRouteView` for the view — on a memory history, and read the
 * URL the router ends up holding:
 *
 *  - the opening tab: Graph when the graph holds entities, Sources when it is
 *    empty, the URL's tab when it names one, and the default for a tab the
 *    workspace does not have;
 *  - a tab change PUSHES a history entry (Back returns to the last tab) and a
 *    selection REPLACES it (Back does not walk through every row clicked);
 *  - another toolkit is another workspace: nothing of the last one carries over;
 *  - on a phone the graph is read only once "Show graph" is pressed;
 *  - an unreadable toolkit is an error, never an empty graph.
 */
import '@/widgets/inventory/ui/__mocks__/noCanvas.mock';

import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
  useParams,
} from '@tanstack/react-router';
import { act, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { renderWithProviders } from '@/widgets/inventory/__tests__/testUtils';
import { BASE, SETTINGS, WIDTHS, atWidth, serveInventory } from '@/widgets/inventory/__tests__/workspaceHarness';

import { INVENTORY_SEARCH } from '@/routes/-search/inventory';

import { InventoryToolkit } from './InventoryToolkit';
import { useInventoryRouteView } from './useInventoryRouteView';

const TOOLKIT_ROUTE = `${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`;
const EMPTY_STATS = { node_count: 0, edge_count: 0, entities_by_type: {}, entities_by_layer: {} };

let restore: () => void = () => undefined;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  window.sessionStorage.clear();
});
afterEach(() => {
  restore();
  restore = () => undefined;
  resetGeneratedClient();
});

/** Two Inventory toolkits, 42 and 43; any other id is not found. */
function serveToolkits(): void {
  server.use(
    http.get(TOOLKIT_ROUTE, ({ params }) => {
      const id = String(params['toolkitId']);
      if (id !== '00000042-0000-4000-8001-000000000000' && id !== '00000043-0000-4000-8001-000000000000') return HttpResponse.json({ error: 'not found' }, { status: 404 });
      return HttpResponse.json({ id: Number(id), name: `Inventory ${id}`, type: 'inventory', settings: SETTINGS });
    }),
  );
}

function ToolkitPage(): React.JSX.Element {
  const { toolkitId } = useParams({ strict: false });
  const { search, onSearchChange } = useInventoryRouteView();
  return <InventoryToolkit projectId={'00000007-0000-4000-8001-000000000000'} toolkitId={toolkitId ?? ''} search={search} onSearchChange={onSearchChange} />;
}

function mount(path: string, validated = true) {
  const rootRoute = createRootRoute({ component: Outlet });
  const router = createRouter({
    routeTree: rootRoute.addChildren([
      createRoute({
        getParentRoute: () => rootRoute,
        path: '/inventory/$toolkitId',
        ...(validated ? { validateSearch: INVENTORY_SEARCH } : {}),
        component: ToolkitPage,
      }),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  renderWithProviders(<RouterProvider router={router as never} />);
  return router;
}

async function workspaceTab(tab: string): Promise<void> {
  await waitFor(
    () => {
      expect(screen.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', tab);
    },
    { timeout: 10_000 },
  );
}

describe('the Inventory page under the router', () => {
  it('opens on Graph when the graph holds entities, leaving the default out of the URL', async () => {
    serveToolkits();
    serveInventory();
    const router = mount('/inventory/00000042-0000-4000-8001-000000000000');
    await workspaceTab('graph');
    expect((router.state.location.search as Record<string, unknown>)['tab'] ?? '').toBe('');
  });

  it('opens on Sources when the graph is empty, and says no source has been run', async () => {
    serveToolkits();
    serveInventory({ get_stats: EMPTY_STATS });
    mount('/inventory/00000042-0000-4000-8001-000000000000');
    await workspaceTab('sources');
    expect(await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 })).toBeVisible();
  });

  it('opens on the tab a link names, with its search and page', async () => {
    serveToolkits();
    const bodies: Array<Record<string, unknown>> = [];
    serveInventory({ search_graph: { query: 'checkout', results: [], total: 120 } }, bodies);
    mount('/inventory/00000042-0000-4000-8001-000000000000?tab=entities&q=checkout&page=2&size=50');
    await workspaceTab('entities');
    expect(await screen.findByTestId('inventory-search-input')).toHaveValue('checkout');
    await waitFor(() => {
      expect(bodies.find((body) => body['tool'] === 'search_graph')).toMatchObject({ top_k: 50, offset: 50 });
    });
  });

  it('reads only text values: a key the router parsed into a number or a list is not the view', async () => {
    serveToolkits();
    const bodies: Array<Record<string, unknown>> = [];
    serveInventory({ search_graph: { query: '', results: [], total: 120 } }, bodies);
    // No validator: TanStack parses `page=3` as the number 3 and `type` as a list.
    mount('/inventory/00000042-0000-4000-8001-000000000000?tab=entities&page=3&type=%5B%22class%22%5D', false);
    await workspaceTab('entities');
    await waitFor(() => {
      expect(bodies.find((body) => body['tool'] === 'search_graph')).toBeDefined();
    });
    const read = bodies.find((body) => body['tool'] === 'search_graph') ?? {};
    expect(read['offset'] ?? 0).toBe(0);
    expect(read).not.toHaveProperty('entity_type');
  });

  it('opens on the default for a tab the workspace does not have', async () => {
    serveToolkits();
    serveInventory();
    mount('/inventory/00000042-0000-4000-8001-000000000000?tab=timeline');
    await workspaceTab('graph');
  });

  it('pushes a tab change, so Back returns to the last tab, and replaces a selection', async () => {
    serveToolkits();
    serveInventory();
    const router = mount('/inventory/00000042-0000-4000-8001-000000000000?tab=sources');
    await workspaceTab('sources');

    await userEvent.click(screen.getByTestId('inventory-tab-entities'));
    await workspaceTab('entities');
    expect(router.state.location.search).toMatchObject({ tab: 'entities' });

    const length = router.history.length;
    await userEvent.click(await screen.findByTestId('inventory-entity-row', undefined, { timeout: 10_000 }));
    await waitFor(() => {
      expect(router.state.location.search).toMatchObject({ tab: 'entities', entity: 'code:checkout-service' });
    });
    // The selection did not add an entry.
    expect(router.history.length).toBe(length);

    act(() => {
      router.history.back();
    });
    await workspaceTab('sources');
  });

  it('gives another toolkit a workspace of its own', async () => {
    serveToolkits();
    serveInventory();
    const router = mount('/inventory/00000042-0000-4000-8001-000000000000?tab=sources');
    await workspaceTab('sources');
    await userEvent.click(screen.getByTestId('inventory-open-ask'));
    await userEvent.type(await screen.findByTestId('inventory-ask-input'), 'What places orders?');

    await act(async () => {
      await router.navigate({ to: '/inventory/$toolkitId', params: { toolkitId: '00000043-0000-4000-8001-000000000000' }, search: { tab: 'sources' } });
    });
    await waitFor(() => {
      expect(screen.getByTestId('inventory-header-name')).toHaveTextContent('Inventory 00000043-0000-4000-8001-000000000000');
    });
    // The half-typed question belonged to toolkit 42.
    expect(screen.queryByTestId('inventory-ask-input')).toBeNull();
  });

  it('on a phone, reads the graph only once "Show graph" is pressed', async () => {
    restore = atWidth(WIDTHS.phone);
    serveToolkits();
    const invoked = serveInventory();
    mount('/inventory/00000042-0000-4000-8001-000000000000');
    await workspaceTab('graph');
    const show = await screen.findByTestId('inventory-graph-show-canvas', undefined, { timeout: 10_000 });
    expect(show).toHaveTextContent('Show graph');
    expect(invoked).not.toContain('get_subgraph');

    await userEvent.click(show);
    await waitFor(
      () => {
        expect(invoked).toContain('get_subgraph');
      },
      { timeout: 10_000 },
    );
    expect(screen.getByTestId('inventory-graph-show-canvas')).toHaveTextContent('Show list');
  });

  it('reports a toolkit it cannot read, not an empty graph', async () => {
    serveToolkits();
    serveInventory();
    mount('/inventory/00009999-0000-4000-8001-000000000000');
    expect(await screen.findByTestId('inventory-toolkit-error', undefined, { timeout: 10_000 })).toBeVisible();
    expect(screen.queryByTestId('inventory-workspace')).toBeNull();
  });
});

describe('the Inventory page without a router', () => {
  it('keeps its view where it is when nothing holds the URL', async () => {
    serveToolkits();
    serveInventory();
    renderWithProviders(<InventoryToolkit projectId={'00000007-0000-4000-8001-000000000000'} toolkitId={'00000042-0000-4000-8001-000000000000'} />);
    await workspaceTab('graph');
    // A tab change is a URL change; with no URL to write, the view stays put
    // rather than failing.
    await userEvent.click(screen.getByTestId('inventory-tab-sources'));
    expect(screen.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'graph');
  });
});
