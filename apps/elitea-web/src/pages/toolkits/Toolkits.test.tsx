import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Outlet, RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import type { AnyRouter } from '@tanstack/react-router';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { delay } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getGetPlatformSettingsMockHandler, getGetPlatformSettingsResponseMock } from '@/shared/api/generated/admin/admin.msw';
import { getListToolkitInstancesMockHandler } from '@/shared/api/generated/toolkits/toolkits.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetConfigForTests } from '@/shared/config/get-config';
import { server } from '@/test/setup';
import { SidePanelHarness } from '@/test/sidePanelHarness';

import { Toolkits, shouldRedirectToCreatePage } from './Toolkits';

/**
 * Small, self-contained `pages/toolkits`-scoped router fixture covering
 * exactly the routes THIS page (`Toolkits`) reads params from / navigates
 * to: `/toolkits/$tab`, `/toolkits/$tab/$toolkitId`, `/toolkits/create`, and
 * the `/mcps/**` siblings. `./__tests__/testRouter.tsx` (this same unit's
 * `EditToolkit`/`CreateToolkit` fixture) does not register `/toolkits/$tab`
 * or any `/mcps/**` route at all — not reused here, a fresh local fixture
 * instead (same "not the real app tree" caveat every sibling `__tests__/
 * testRouter.tsx` in this codebase already documents).
 */
function buildTestRouter(initialPath: string, content: ReactElement, projectId: string | undefined): AnyRouter {
  const rootRoute = createRootRoute({ component: () => <Outlet /> });

  const toolkitsTabRoute = createRoute({ getParentRoute: () => rootRoute, path: '/toolkits/$tab', component: () => content });
  const toolkitsDetailRoute = createRoute({ getParentRoute: () => rootRoute, path: '/toolkits/$tab/$toolkitId' });
  const toolkitsCreateRoute = createRoute({ getParentRoute: () => rootRoute, path: '/toolkits/create' });
  const mcpsTabRoute = createRoute({ getParentRoute: () => rootRoute, path: '/mcps/$tab', component: () => content });
  const mcpsDetailRoute = createRoute({ getParentRoute: () => rootRoute, path: '/mcps/$tab/$mcpId' });
  const mcpsCreateRoute = createRoute({ getParentRoute: () => rootRoute, path: '/mcps/create' });

  const routeTree = rootRoute.addChildren([
    toolkitsTabRoute,
    toolkitsDetailRoute,
    toolkitsCreateRoute,
    mcpsTabRoute,
    mcpsDetailRoute,
    mcpsCreateRoute,
  ]);

  return createRouter({
    routeTree,
    history: createMemoryHistory({ initialEntries: [initialPath] }),
    context: { auth: { getSelectedProjectId: () => projectId } },
  });
}

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function createTestQueryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
}

function renderToolkitsPage(content: ReactElement, initialPath: string, projectId: string | undefined) {
  const queryClient = createTestQueryClient();
  const router = buildTestRouter(initialPath, content, projectId);
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider
        theme={theme}
        defaultMode={DEFAULT_COLOR_SCHEME}
      >
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return { ...view, router, queryClient };
}

const globals = globalThis as unknown as Record<string, unknown>;

/** Same `elitea_ui_config` global + `resetConfigForTests` pattern `pages/agents/Applications.test.tsx` already establishes for exercising `isPublicProject`-gated behaviour. */
function setPublicProjectConfig(publicProjectId: string): void {
  globals['elitea_ui_config'] = {
    vite_server_url: 'https://elitea.example',
    vite_base_uri: '/',
    vite_public_project_id: publicProjectId,
  };
  resetConfigForTests();
}

function toolkitRow(overrides: Partial<Record<string, unknown>> = {}) {
  return {
    id: 'tk-1',
    type: 'github',
    name: 'My GitHub',
    description: '',
    settings: {},
    meta: {},
    created_at: '2026-01-01T00:00:00Z',
    author_id: '00000001-0000-4000-8001-000000000000',
    ...overrides,
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  // `ToolkitsList`'s own `useIsMcpVisible()` reads this real platform-wide
  // toggle (`GET /platform_settings`); the GENERATED default mock returns
  // `mcp_enabled: faker.datatype.boolean()` — a coin flip. Left unmocked,
  // roughly half of all runs would have `isMcpVisible` resolve `false` and
  // silently filter every MCP-typed row back out of the rendered list,
  // flaking the MCP-scoped tests below. Forced `true` (permissive) here so
  // this file's own real `isMCP` scoping (this page's OWN filter, upstream
  // of that toggle) is what every assertion is actually exercising.
  //
  // `mcp_in_menu_enabled` is pinned for EXACTLY the same reason, and is the
  // second half of the same toggle (A14, issue 200): `useIsMcpVisible` now
  // reads both flags, as the baseline always did, and the generated mock
  // randomises this one too — `faker.helpers.arrayElement([boolean,
  // undefined])`, so it is a coin flip that lands on `false` about a third of
  // the time. Pinning only `mcp_enabled` left that second coin flip live, and
  // it flaked this file's MCP-scoped tests until it was found.
  server.use(
    getGetPlatformSettingsMockHandler(
      getGetPlatformSettingsResponseMock({ mcp_enabled: true, mcp_in_menu_enabled: true }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
});

describe('shouldRedirectToCreatePage (pure)', () => {
  const base = {
    isPublicProject: false,
    isLoading: false,
    isError: false,
    hasMoreRawPages: false,
    scopedItemCount: 0,
    selectedTypesCount: 0,
  };

  it('is true when every gate passes (private project, not loading, no error, no more pages, zero scoped items, no type filter)', () => {
    expect(shouldRedirectToCreatePage(base)).toBe(true);
  });

  it('is false for the public project', () => {
    expect(shouldRedirectToCreatePage({ ...base, isPublicProject: true })).toBe(false);
  });

  it('is false while loading', () => {
    expect(shouldRedirectToCreatePage({ ...base, isLoading: true })).toBe(false);
  });

  it('is false on error', () => {
    expect(shouldRedirectToCreatePage({ ...base, isError: true })).toBe(false);
  });

  it('is false while more raw pages remain unloaded', () => {
    expect(shouldRedirectToCreatePage({ ...base, hasMoreRawPages: true })).toBe(false);
  });

  it('is false with a non-zero scoped item count', () => {
    expect(shouldRedirectToCreatePage({ ...base, scopedItemCount: 5 })).toBe(false);
  });

  it('is false with an active type filter', () => {
    expect(shouldRedirectToCreatePage({ ...base, selectedTypesCount: 1 })).toBe(false);
  });

  it('is false while a search is on: no match is not an empty project (issue 2910)', () => {
    expect(shouldRedirectToCreatePage({ ...base, searching: true })).toBe(false);
  });
});

describe('Toolkits', () => {
  it('lists the toolkits again on a second visit that finds the page already cached (regression: the cached page was never accumulated, so the "new toolkit" view showed)', async () => {
    server.use(getListToolkitInstancesMockHandler({ rows: [toolkitRow({ id: 'tk-1', name: 'My GitHub', type: 'github' })], total: 1 }));
    // A fresh cache entry that is not refetched on remount: what a second visit sees.
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    const mountPage = () =>
      render(
        <QueryClientProvider client={queryClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            <RouterProvider router={buildTestRouter('/toolkits/all', <Toolkits />, 'proj-1')} />
          </ThemeProvider>
        </QueryClientProvider>,
      );

    const first = mountPage();
    expect(await screen.findByText('My GitHub')).toBeInTheDocument();
    first.unmount();

    mountPage();
    expect(await screen.findByText('My GitHub')).toBeInTheDocument();
  });

  it('renders the real, fetched toolkit cards (regression: R1 — used to render a permanently-blank placeholder Box with no data fetch at all)', async () => {
    server.use(getListToolkitInstancesMockHandler({ rows: [toolkitRow({ id: 'tk-1', name: 'My GitHub', type: 'github' })], total: 1 }));

    renderToolkitsPage(<Toolkits />, '/toolkits/all', 'proj-1');

    expect(await screen.findByText('My GitHub')).toBeInTheDocument();
    expect(screen.getByTestId('toolkit-card')).toBeInTheDocument();
  });

  it('scopes to non-MCP rows on the /toolkits surface, hiding MCP-typed rows', async () => {
    server.use(
      getListToolkitInstancesMockHandler({
        rows: [toolkitRow({ id: 'tk-1', name: 'My GitHub', type: 'github' }), toolkitRow({ id: 'tk-2', name: 'My MCP Server', type: 'mcp' })],
        total: 2,
      }),
    );

    renderToolkitsPage(<Toolkits />, '/toolkits/all', 'proj-1');

    expect(await screen.findByText('My GitHub')).toBeInTheDocument();
    expect(screen.queryByText('My MCP Server')).not.toBeInTheDocument();
  });

  it('scopes to MCP-typed rows on the /mcps surface (isMCP), hiding non-MCP rows', async () => {
    server.use(
      getListToolkitInstancesMockHandler({
        rows: [toolkitRow({ id: 'tk-1', name: 'My GitHub', type: 'github' }), toolkitRow({ id: 'tk-2', name: 'My MCP Server', type: 'mcp' })],
        total: 2,
      }),
    );

    renderToolkitsPage(<Toolkits isMCP />, '/mcps/all', 'proj-1');

    expect(await screen.findByText('My MCP Server')).toBeInTheDocument();
    expect(screen.queryByText('My GitHub')).not.toBeInTheDocument();
  });

  it('navigates to the toolkit detail route when a card is clicked', async () => {
    server.use(getListToolkitInstancesMockHandler({ rows: [toolkitRow({ id: 'tk-7', name: 'My GitHub', type: 'github' })], total: 1 }));
    const user = userEvent.setup();

    const { router } = renderToolkitsPage(<Toolkits />, '/toolkits/all', 'proj-1');

    await user.click(await screen.findByText('My GitHub'));

    await waitFor(() => expect(router.state.location.pathname).toBe('/toolkits/all/tk-7'));
  });

  it('shows the create CTA (not the plain "Nothing found" placeholder) for a genuinely empty PUBLIC project, and does not auto-redirect away from the list', async () => {
    setPublicProjectConfig('proj-1');
    server.use(getListToolkitInstancesMockHandler({ rows: [], total: 0 }));

    const { router } = renderToolkitsPage(<Toolkits />, '/toolkits/all', 'proj-1');

    expect(await screen.findByText('No toolkits yet')).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/toolkits/all');
  });

  it('auto-redirects a genuinely empty PRIVATE project straight to the Create page (regression: R1 — the old blank-placeholder page never fetched data, so this redirect could never fire)', async () => {
    server.use(getListToolkitInstancesMockHandler({ rows: [], total: 0 }));

    const { router } = renderToolkitsPage(<Toolkits />, '/toolkits/all', 'proj-1');

    await waitFor(() => expect(router.state.location.pathname).toBe('/toolkits/create'));
  });

  it('does not take a non-empty list to the Create page while a refetch is in flight (#2000)', async () => {
    // The first page holds toolkits only (no MCP among them) and the server has more rows:
    // that is "not known to be empty". Re-entering the page refetches, and during that fetch
    // `hasMore` reads false — the gate must not read that as "nothing more to load".
    const rows = [toolkitRow({ id: 'tk-1', name: 'My GitHub', type: 'github' })];
    let calls = 0;
    server.use(
      getListToolkitInstancesMockHandler(async () => {
        calls += 1;
        if (calls > 1) await delay(300);
        return { rows, total: 40 };
      }),
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const mountPage = () => {
      const router = buildTestRouter('/mcps/all', <Toolkits isMCP />, 'proj-1');
      const view = render(
        <QueryClientProvider client={queryClient}>
          <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
            <RouterProvider router={router} />
          </ThemeProvider>
        </QueryClientProvider>,
      );
      return { router, view };
    };
    const first = mountPage();
    await waitFor(() => expect(calls).toBe(1));
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 100));
    });
    first.view.unmount();

    // The second visit: the cached rows paint at once, a refetch (300ms) runs behind them.
    const { router } = mountPage();
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 150));
    });
    expect(calls).toBe(2);
    expect(router.state.location.pathname).toBe('/mcps/all');
  });

  it('asks the server for MCPs only on /mcps and for plain toolkits on /toolkits (issue 2092: MCPs past the first page of toolkits left the list empty)', async () => {
    const seen: string[] = [];
    server.use(
      getListToolkitInstancesMockHandler(({ request }) => {
        seen.push(new URL(request.url).searchParams.get('mcp') ?? 'absent');
        return { rows: [toolkitRow({ id: 'tk-2', name: 'My MCP Server', type: 'mcp' })], total: 1 };
      }),
    );

    renderToolkitsPage(<Toolkits isMCP />, '/mcps/all', 'proj-1');

    expect(await screen.findByText('My MCP Server')).toBeInTheDocument();
    expect(seen).toEqual(['true']);
  });

  it('renders the MCPs search and list-panel test hook when isMCP is true', async () => {
    server.use(getListToolkitInstancesMockHandler({ rows: [], total: 0 }));
    setPublicProjectConfig('proj-1');

    renderToolkitsPage(<SidePanelHarness><Toolkits isMCP /></SidePanelHarness>, '/mcps/all', 'proj-1');

    expect(await screen.findByRole('textbox', { name: 'Search MCPs' })).toBeInTheDocument();
    expect(screen.getByTestId('mcps-list-panel')).toBeInTheDocument();
  });

  /**
   * COMPOSITION ROOT — one surface, so no tab and no toolbar row: the search
   * is in the right sidebar's List tab (ADR-0051), and the shell's breadcrumb
   * names the page.
   */
  it('renders its search in the List tab, with no toolbar row, tab or heading of its own', async () => {
    server.use(getListToolkitInstancesMockHandler({ rows: [], total: 0 }));
    setPublicProjectConfig('proj-1');
    renderToolkitsPage(<SidePanelHarness><Toolkits /></SidePanelHarness>, '/toolkits/all', 'proj-1');

    const tab = await screen.findByTestId('side-panel-tab-list');
    expect(await within(tab).findByRole('textbox', { name: 'Search toolkits' })).toBeInTheDocument();
    expect(screen.queryByTestId('page-toolbar')).toBeNull();
    expect(screen.queryByRole('tablist')).toBeNull();
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });

  /**
   * Issue 2910: the search and the types filter used to run over the rows loaded so far, so a match past the first page
   * was never found. They go to the list endpoint, which filters the whole project and totals the matches.
   */
  describe('search and type filter on the server (issue 2910)', () => {
    interface Seen { readonly query: string | null; readonly types: string[]; readonly offset: string | null }

    function serveFiltered(seen: Seen[]): void {
      const all = [
        toolkitRow({ id: 'tk-1', name: 'My GitHub', type: 'github' }),
        toolkitRow({ id: 'tk-2', name: 'Team Jira', type: 'jira' }),
      ];
      server.use(
        getListToolkitInstancesMockHandler(({ request }) => {
          const params = new URL(request.url).searchParams;
          const query = params.get('query');
          const types = params.getAll('type');
          seen.push({ query, types, offset: params.get('offset') });
          const rows = all.filter((row) => (query === null || row.name.toLowerCase().includes(query.toLowerCase())) && (types.length === 0 || types.includes(row.type)));
          return { rows, total: rows.length };
        }),
      );
    }

    it('narrows the cards to the URL search, asking the server for it', async () => {
      const seen: Seen[] = [];
      serveFiltered(seen);
      renderToolkitsPage(<Toolkits />, '/toolkits/all?query=jira', 'proj-1');

      expect(await screen.findByText('Team Jira')).toBeInTheDocument();
      expect(screen.queryByText('My GitHub')).not.toBeInTheDocument();
      expect(seen.map((call) => call.query)).toEqual(['jira']);
    });

    it('sends a typed search once it has rested, not once per keystroke, and starts at the first page', async () => {
      const seen: Seen[] = [];
      serveFiltered(seen);
      setPublicProjectConfig('proj-1');
      renderToolkitsPage(<SidePanelHarness><Toolkits /></SidePanelHarness>, '/toolkits/all', 'proj-1');
      await screen.findByText('My GitHub');

      const tab = await screen.findByTestId('side-panel-tab-list');
      await userEvent.setup().type(await within(tab).findByRole('textbox', { name: 'Search toolkits' }), 'jira');

      await waitFor(() => expect(seen.at(-1)?.query).toBe('jira'));
      expect(seen.map((call) => call.query)).toEqual([null, 'jira']);
      expect(seen.at(-1)?.offset).toBe('0');
      await waitFor(() => expect(screen.queryByText('My GitHub')).not.toBeInTheDocument());
    });

    it('goes back to the first page when the search changes after a later page was loaded', async () => {
      // The list loads its next page when the end-of-list sentinel is seen: here it is always seen.
      vi.stubGlobal('IntersectionObserver', class { private readonly callback: (entries: { isIntersecting: boolean }[]) => void; constructor(callback: (entries: { isIntersecting: boolean }[]) => void) { this.callback = callback; } observe() { this.callback([{ isIntersecting: true }]); } disconnect() {} });
      try {
        const offsets: { query: string | null; offset: string | null }[] = [];
        server.use(
          getListToolkitInstancesMockHandler(({ request }) => {
            const params = new URL(request.url).searchParams;
            const offset = Number(params.get('offset') ?? '0');
            offsets.push({ query: params.get('query'), offset: params.get('offset') });
            const rows = Array.from({ length: 20 }, (_, i) => toolkitRow({ id: `tk-${String(offset + i)}`, name: `Toolkit ${String(offset + i)}` }));
            return { rows, total: 40 };
          }),
        );
        setPublicProjectConfig('proj-1');
        renderToolkitsPage(<SidePanelHarness><Toolkits /></SidePanelHarness>, '/toolkits/all', 'proj-1');
        await waitFor(() => expect(offsets.map((call) => call.offset)).toContain('20'));

        const tab = await screen.findByTestId('side-panel-tab-list');
        await userEvent.setup().type(await within(tab).findByRole('textbox', { name: 'Search toolkits' }), 'kit');

        await waitFor(() => expect(offsets.some((call) => call.query === 'kit')).toBe(true));
        expect(offsets.find((call) => call.query === 'kit')?.offset).toBe('0');
      } finally {
        vi.unstubAllGlobals();
      }
    });

    it('keeps the previous results on screen, with a busy indicator, while a new search loads', async () => {
      let release: () => void = () => undefined;
      const gate = new Promise<void>((resolve) => { release = resolve; });
      server.use(
        getListToolkitInstancesMockHandler(async ({ request }) => {
          const query = new URL(request.url).searchParams.get('query');
          if (query !== null) await gate;
          const rows = [toolkitRow({ id: 'tk-1', name: 'My GitHub', type: 'github' }), toolkitRow({ id: 'tk-2', name: 'Team Jira', type: 'jira' })];
          const kept = query === null ? rows : rows.filter((row) => row.name.toLowerCase().includes(query.toLowerCase()));
          return { rows: kept, total: kept.length };
        }),
      );
      setPublicProjectConfig('proj-1');
      renderToolkitsPage(<SidePanelHarness><Toolkits /></SidePanelHarness>, '/toolkits/all', 'proj-1');
      await screen.findByText('My GitHub');

      const tab = await screen.findByTestId('side-panel-tab-list');
      await userEvent.setup().type(await within(tab).findByRole('textbox', { name: 'Search toolkits' }), 'jira');

      // The new search is in flight: the old cards are still there and the list says it is refreshing.
      expect(await screen.findByTestId('toolkits-refreshing')).toBeInTheDocument();
      expect(screen.getByText('My GitHub')).toBeInTheDocument();
      expect(screen.getByText('Team Jira')).toBeInTheDocument();

      release();
      await waitFor(() => expect(screen.queryByText('My GitHub')).not.toBeInTheDocument());
      expect(screen.getByText('Team Jira')).toBeInTheDocument();
      expect(screen.queryByTestId('toolkits-refreshing')).not.toBeInTheDocument();
    });

    it('does not send an auto-redirect to Create when a search matches nothing in a project that has toolkits', async () => {
      const seen: Seen[] = [];
      serveFiltered(seen);
      const { router } = renderToolkitsPage(<Toolkits />, '/toolkits/all?query=zzz', 'proj-1');

      await waitFor(() => expect(seen).toHaveLength(1));
      await act(async () => { await delay(50); });
      expect(router.state.location.pathname).toBe('/toolkits/all');
    });

    it('asks the server for the picked type, keeps the other types listed, and starts over at the first page', async () => {
      const seen: Seen[] = [];
      serveFiltered(seen);
      setPublicProjectConfig('proj-1');
      renderToolkitsPage(<SidePanelHarness><Toolkits /></SidePanelHarness>, '/toolkits/all', 'proj-1');
      await screen.findByText('My GitHub');

      const tab = await screen.findByTestId('side-panel-tab-list');
      await userEvent.setup().click(await within(tab).findByText('jira'));

      await waitFor(() => expect(seen.at(-1)?.types).toEqual(['jira']));
      expect(seen.at(-1)?.offset).toBe('0');
      await waitFor(() => expect(screen.queryByText('My GitHub')).not.toBeInTheDocument());
      // The filtered page holds only jira rows, yet github is still there to pick.
      expect(within(tab).getByText('github')).toBeInTheDocument();
    });
  });
});
