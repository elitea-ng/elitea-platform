import type { ReactElement } from 'react';

import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router';
import { render } from '@testing-library/react';
import type { RenderResult } from '@testing-library/react';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

/**
 * Render fixture for `pages/admin/**`, in the same shape as
 * `pages/settings/__tests__/testRouter.tsx`.
 *
 * `renderAdminRoute` deliberately does NOT mount a router: most admin pages never
 * call `useSearch`/`useNavigate`, and a router there would add a second route tree
 * for tests to drift against. A page that keeps state in the address (the Agent
 * rules tabs) uses `renderAdminRouteAt`, a memory router with that one page.
 */
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function createTestQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: 0 },
      mutations: { retry: false },
    },
  });
}

export interface RenderAdminRouteResult extends RenderResult {
  readonly queryClient: QueryClient;
}

export function renderAdminRoute(
  content: ReactElement,
  options: { queryClient?: QueryClient } = {},
): RenderAdminRouteResult {
  const queryClient = options.queryClient ?? createTestQueryClient();

  const view = render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        {content}
      </ThemeProvider>
    </QueryClientProvider>,
  );

  return { ...view, queryClient };
}

export interface RenderAdminRouteAtResult extends RenderAdminRouteResult {
  readonly location: () => { readonly pathname: string; readonly search: string };
}

/** Renders one page at `url` under a memory router, so the page may read and write its address. */
export async function renderAdminRouteAt(
  content: ReactElement,
  url: string,
  options: { queryClient?: QueryClient } = {},
): Promise<RenderAdminRouteAtResult> {
  const queryClient = options.queryClient ?? createTestQueryClient();
  const root = createRootRoute();
  const path = url.split(/[?#]/)[0] ?? '/';
  const page = createRoute({ getParentRoute: () => root, path, component: () => content });
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: [url] }),
  });
  await router.load();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router as never} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  const location = () => ({ pathname: router.state.location.pathname, search: router.state.location.searchStr });
  return { ...view, queryClient, location };
}
