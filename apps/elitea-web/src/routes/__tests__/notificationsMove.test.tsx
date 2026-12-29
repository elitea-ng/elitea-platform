/**
 * The notification centre moved from `/settings/notifications` to
 * `/notifications`. The old address stays: the server stores it in push
 * payloads and bell links, and people bookmarked it. These tests mount the
 * real route tree and follow the old address.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router';
import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';
import { render, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import { stubAuthContext } from '@/app/router-context';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { routeTree } from '../../routeTree.gen';

const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const PUSHED = '00000041-0000-4000-8001-000000000000';

afterEach(() => queryClient.clear());

function mountAt(path: string) {
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [path] }), context: { auth: stubAuthContext } });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <CssBaseline />
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return router;
}

describe('the old notifications address', () => {
  it('redirects to /notifications', async () => {
    const router = mountAt('/settings/notifications');
    await waitFor(() => expect(router.state.location.pathname).toBe('/notifications'));
    expect(router.state.matches.at(-1)?.routeId).toBe('/_shell/notifications');
  });

  it('keeps the pushed row in the query, as the server and the push worker send it', async () => {
    const router = mountAt(`/settings/notifications?notification=${PUSHED}`);
    await waitFor(() => expect(router.state.location.pathname).toBe('/notifications'));
    expect(router.state.location.search).toEqual({ notification: PUSHED });
  });

  it('replaces the old entry, so Back does not return to the redirect', async () => {
    const router = mountAt('/settings/notifications');
    await waitFor(() => expect(router.state.location.pathname).toBe('/notifications'));
    expect(router.history.length).toBe(1);
  });
});
