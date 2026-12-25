/**
 * The rail's header row: the bell sits beside the logo (not at the bottom of
 * the rail), and the collapse toggle is a button in the same row.
 *
 * The bell reads `useRouteContext`/`useNavigate`, so the header renders
 * inside a router.
 */
import type { ReactElement } from 'react';

import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';

import { buildEliteaTheme, DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME } from '@/shared/brand';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { SidebarHeader } from '../ui/SidebarHeader';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

async function renderHeader(collapsed: boolean): Promise<void> {
  const auth = { getUser: () => ({ personal_project_id: '00000001-0000-4000-8001-000000000000' }), getSelectedProjectId: () => undefined };
  const rootRoute = createRootRoute();
  const homeRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/',
    component: () => (<SidebarHeader collapsed={collapsed} onToggleCollapsed={() => {}} />) as ReactElement,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([homeRoute]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth },
  });
  await router.load();

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <CssBaseline />
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </ThemeProvider>,
  );
}

describe('SidebarHeader — the notification bell sits in the header row', () => {
  it('renders the bell inside the same row as the logo toggle', async () => {
    await renderHeader(false);

    const toggle = screen.getByTestId('sidebar-toggle');
    const bell = screen.getByTestId('sidebar-notification-button');

    // `contains` rather than comparing parents directly, because the bell
    // brings its own wrapper. What matters is that it lives inside the header
    // row — which stops being true the moment it moves back beside the footer.
    const headerRow = toggle.parentElement;
    expect(headerRow).not.toBeNull();
    expect(headerRow?.contains(bell)).toBe(true);
  });

  it('keeps the bell in the collapsed rail, as an icon', async () => {
    await renderHeader(true);

    expect(screen.getByTestId('sidebar-toggle')).toBeInTheDocument();
    expect(screen.getByTestId('sidebar-notification-button')).toBeInTheDocument();
  });

  it('carries the collapse toggle in the header row, named for what it does', async () => {
    await renderHeader(false);
    const toggle = screen.getByTestId('sidebar-collapse-toggle');
    expect(toggle).toHaveAccessibleName('Collapse sidebar');
    expect(screen.getByTestId('sidebar-toggle').parentElement?.contains(toggle)).toBe(true);
  });

  it('spaces the open row on the spacing scale, and keeps the logo on its start edge', async () => {
    await renderHeader(false);
    const logo = screen.getByTestId('sidebar-toggle');
    const row = getComputedStyle(logo.parentElement as HTMLElement);
    expect([row.paddingTop, row.paddingRight, row.paddingBottom, row.paddingLeft]).toEqual(['0px', spacingStep(1), '0px', spacingStep(2)]);
    // The space inside the button is a fixed size, so it does not follow the density.
    expect(rulesOf(logo)).toContain('margin: 0px 0px 0px calc(-0.5rem)');
  });

  it('spaces the collapsed row on the spacing scale', async () => {
    await renderHeader(true);
    const logo = screen.getByTestId('sidebar-toggle');
    expect(rulesOf(logo.parentElement as HTMLElement)).toContain(`padding: ${spacingStep(1)} 0px`);
    expect(getComputedStyle(logo).marginLeft).toBe('0px');
  });
});
