import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { AuthContext, RouterContext } from '@/app/router-context';
import { resetConfigForTests } from '@/shared/config/get-config';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { routeTree } from '../../routeTree.gen';

/**
 * Real router mount (§6.2), so `AppShell` mounts for real too. `AppShell`
 * needs BOTH providers a bare `RouterProvider` doesn't supply:
 *
 *  - a `QueryClient`: `useProjectOptions` -> `useListProjects` -> `useQuery`
 *    throws "No QueryClient set" without one.
 *  - a MUI `ThemeProvider`: `AppShell`'s `sx` callbacks read `theme.palette`,
 *    which throws "Cannot read properties of undefined (reading 'palette')"
 *    against MUI's context-less default theme.
 *
 * Both errors were swallowed by the router's own error boundary, rendering
 * "Something went wrong!" instead of surfacing in the test output — which is
 * why this needed reading the boundary's DOM dump, not just the assertion
 * failure, to find. Same shared-instance pattern as this directory's sibling
 * `settingsLayout.test.tsx`, which already solved this for its own suite.
 */
const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: false } },
});
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

beforeEach(() => {
  resetConfigForTests();
  vi.stubEnv('VITE_SERVER_URL', 'https://elitea.example');
  vi.stubEnv('VITE_BASE_URI', '/app/');
  vi.stubEnv('VITE_PUBLIC_PROJECT_ID', '11');
});

afterEach(() => {
  vi.unstubAllEnvs();
  resetConfigForTests();
  queryClient.clear();
});

/**
 * Full-router integration companion to `guards.test.ts`'s pure-function
 * proofs: mounts the REAL generated route tree with a REAL `RouterProvider`
 * (no mocking of the router — §6.2) and asserts the guard actually changes
 * where navigation lands, not just that the isolated function would redirect.
 */
function mountAt(path: string, auth: AuthContext) {
  // The page guards read the selected project from the store the shell fills; the router context says the same here.
  const selected = auth.getSelectedProjectId();
  useSelectedProjectStore.setState({ project: selected === undefined ? null : { id: selected, name: 'Project' } });
  const history = createMemoryHistory({ initialEntries: [path] });
  const router = createRouter({ routeTree, history, context: { auth } satisfies RouterContext });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider
        theme={theme}
        defaultMode={DEFAULT_COLOR_SCHEME}
      >
        <CssBaseline />
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return router;
}

describe('SkillsGuard (full router)', () => {
  it('RED/GREEN (b): a public-project user navigating to /skills/all is redirected to /chat before it renders', async () => {
    const router = mountAt('/skills/all', {
      getUser: () => ({ id: 'u1', permissions: ['models.chat.folders.get'] }),
      getSelectedProjectId: () => '11', // matches VITE_PUBLIC_PROJECT_ID in default test env
    });

    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/chat');
    });
    // `/chat` now renders the real `ChatPage` composition root (C6), not the
    // `RouteShell` placeholder this test originally asserted on — its
    // absence here is itself the proof the real page took over the route.
    expect(screen.queryByTestId('route-shell')).not.toBeInTheDocument();
  });

  it('a non-public-project user navigating to /skills/all renders the skills tab list, not a redirect', async () => {
    const router = mountAt('/skills/all', {
      getUser: () => ({ id: 'u1', permissions: ['models.chat.folders.get'] }),
      getSelectedProjectId: () => '999',
    });

    // `/skills/:tab` now renders the real `Skills` page (Phase 1a), not the
    // `RouteShell` placeholder this assertion originally used as a proxy for
    // "the route rendered" — so it asserts on the page's own heading
    // instead. The guard's actual claim (no redirect fired) is the
    // `pathname` check below; this one proves the route reached its target
    // rather than an error boundary.
    // Scoped to the heading role: "Skills" also appears as the sidebar's own
    // nav label, which is present on every route and would make a bare text
    // query pass without the page ever rendering.
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Skills', level: 1 })).toBeInTheDocument();
    });
    expect(screen.queryByTestId('route-shell')).not.toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/skills/all');
  });
});

describe('IndexRoute (full router)', () => {
  it('renders the loading state at "/" while user.id is not yet known (no redirect fires)', async () => {
    const router = mountAt('/', {
      getUser: () => undefined,
      getSelectedProjectId: () => undefined,
    });

    await waitFor(() => {
      expect(router.state.status).toBe('idle');
    });
    expect(router.state.location.pathname).toBe('/');
    expect(screen.getByRole('status')).toHaveTextContent('Loading');
  });
});
