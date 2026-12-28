/**
 * The admin layout over the console capability document (ADR-0059 R3.1b,
 * issue 2611).
 *
 * The navigation is drawn from the document alone, so until it answers the
 * navigation is unknown: a pending read shows a loading state and a failed
 * read shows an error with a retry control and no navigation item, never an
 * empty navigation, which would read as "no access". Once it answers, the
 * six labelled areas render; the two unlabelled groups are gone (R4.9, issue
 * 2623).
 */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getGetAdminConsoleDocumentMockHandler,
  getGetAdminConsoleDocumentResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { installWebStorageShim } from '../../test/webstorage';
import { AdminLayout } from './AdminLayout';

installWebStorageShim();

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

async function mountLayout(): Promise<void> {
  const rootRoute = createRootRoute({ component: () => <AdminLayout /> });
  const indexRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/',
    component: () => <p data-testid="admin-layout-page">page</p>,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([indexRoute]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId('admin-layout-page');
}

function failConsoleRead(): void {
  server.use(http.get('*/console/capabilities', () => new HttpResponse(null, { status: 503 })));
}

describe('AdminLayout with the document-driven navigation', () => {
  it('shows a loading state while the document is pending', async () => {
    server.use(getGetAdminConsoleDocumentMockHandler(() => new Promise(() => {})));
    await mountLayout();

    expect(screen.getByTestId('admin-console-loading')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
    expect(screen.queryByTestId('admin-console-error')).not.toBeInTheDocument();
  });

  it('shows an error with a retry control and no navigation item when the read fails', async () => {
    failConsoleRead();
    await mountLayout();

    expect(await screen.findByTestId('admin-console-error')).toBeInTheDocument();
    expect(screen.getByTestId('admin-console-retry')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
    expect(screen.queryAllByTestId(/^admin-nav-item-/)).toHaveLength(0);
  });

  it('reads the document again from the retry control and leaves the error state when it answers', async () => {
    failConsoleRead();
    await mountLayout();
    await screen.findByTestId('admin-console-error');

    server.use(getGetAdminConsoleDocumentMockHandler(getGetAdminConsoleDocumentResponseMock()));
    await userEvent.click(screen.getByTestId('admin-console-retry'));

    await waitFor(() => expect(screen.queryByTestId('admin-console-error')).not.toBeInTheDocument());
    expect(screen.queryByTestId('admin-console-loading')).not.toBeInTheDocument();
  });
});

describe('AdminLayout when the server refuses the document itself', () => {
  it('says so, offers no retry and shows no navigation item', async () => {
    server.use(http.get('*/console/capabilities', () => new HttpResponse(null, { status: 403 })));
    await mountLayout();

    expect(await screen.findByTestId('admin-console-refused')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-console-retry')).not.toBeInTheDocument();
    expect(screen.queryAllByTestId(/^admin-nav-item-/)).toHaveLength(0);
  });
});

describe('AdminLayout once the document answers', () => {
  it('renders the work views and the pages of the current one', async () => {
    server.use(getGetAdminConsoleDocumentMockHandler(getGetAdminConsoleDocumentResponseMock()));
    await mountLayout();

    expect(await screen.findByTestId('admin-nav-view-pages-people_projects')).toBeInTheDocument();
    expect(screen.getByTestId('admin-nav-item-users')).toBeInTheDocument();
  });

  it('renders no navigation for a document that opens no item', async () => {
    server.use(
      getGetAdminConsoleDocumentMockHandler({ ...getGetAdminConsoleDocumentResponseMock(), areas: [], roles: [] }),
    );
    await mountLayout();

    await waitFor(() => expect(screen.queryByTestId('admin-console-loading')).not.toBeInTheDocument());
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
    expect(screen.queryAllByTestId(/^admin-nav-item-/)).toHaveLength(0);
  });

  it('shows only the signed-out notice after End now in a break-glass session', async () => {
    const elevation = {
      id: '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a',
      level: 'super_admin',
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
      server_time: new Date().toISOString(),
    };
    server.use(
      getGetAdminConsoleDocumentMockHandler({ ...getGetAdminConsoleDocumentResponseMock(), elevation }),
      http.post('*/console/access/elevations/:id/end', ({ params }) =>
        HttpResponse.json({ id: String(params.id), state: 'review_pending', path: 'sealed' }),
      ),
    );
    await mountLayout();
    await userEvent.click(await screen.findByTestId('break-glass-banner-end'));

    const notice = await screen.findByTestId('break-glass-signed-out');
    expect(notice).toHaveTextContent('You are signed out');
    expect(screen.getByTestId('break-glass-signed-out-link')).toHaveAttribute('href', '/auth/break-glass');
    expect(screen.queryByTestId('admin-layout-page')).not.toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
    expect(screen.queryByTestId('break-glass-banner')).not.toBeInTheDocument();
  });
});


describe('AdminLayout and the console assistant', () => {
  const PANEL = '6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b';

  /** The document with the server's one answer, or without the field (an older server). */
  function consoleDocument(available: boolean | undefined): Record<string, unknown> {
    const { assistant_available: _dropped, ...rest } = getGetAdminConsoleDocumentResponseMock() as Record<string, unknown>;
    return { ...rest, elevation: null, ...(available === undefined ? {} : { assistant_available: available }) };
  }

  function servePanel(closed: string[] = []): void {
    server.use(
      http.post('*/console/assistant/panels', () =>
        HttpResponse.json({ panel_id: PANEL, expires_at: new Date(Date.now() + 900_000).toISOString(), personal_data: 'hidden' }, { status: 201 }),
      ),
      http.delete('*/console/assistant/panels/:id', ({ params }) => {
        closed.push(String(params['id']));
        return new HttpResponse(null, { status: 204 });
      }),
    );
  }

  it('offers the assistant when the document says it is available, and opens the panel from the button', async () => {
    const closed: string[] = [];
    server.use(getGetAdminConsoleDocumentMockHandler(consoleDocument(true) as never));
    servePanel(closed);
    await mountLayout();
    await userEvent.click(await screen.findByTestId('assistant-open'));
    expect(await screen.findByTestId('assistant-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('assistant-open')).not.toBeInTheDocument();
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByTestId('assistant-panel')).not.toBeInTheDocument());
    await waitFor(() => expect(closed).toEqual([PANEL]));
    // The focus is back on the button.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId('assistant-open')));
  });

  it.each([
    ['says it is not', false],
    ['has no such field (an older server)', undefined],
  ])('does not offer it when the document %s', async (_name, available) => {
    server.use(getGetAdminConsoleDocumentMockHandler(consoleDocument(available) as never));
    await mountLayout();
    await screen.findByTestId('admin-nav');
    expect(screen.queryByTestId('assistant-open')).not.toBeInTheDocument();
  });

  it('keeps an open panel open when a later read says the assistant is not available', async () => {
    server.use(getGetAdminConsoleDocumentMockHandler(consoleDocument(true) as never));
    servePanel();
    await mountLayout();
    await userEvent.click(await screen.findByTestId('assistant-open'));
    expect(await screen.findByTestId('assistant-input')).toBeInTheDocument();
    server.use(getGetAdminConsoleDocumentMockHandler(consoleDocument(false) as never));
    window.dispatchEvent(new Event('focus'));
    await new Promise((resolve) => setTimeout(resolve, 300));
    expect(screen.getByTestId('assistant-panel')).toBeInTheDocument();
    // Closed by the person, the button does not come back.
    await userEvent.keyboard('{Escape}');
    await waitFor(() => expect(screen.queryByTestId('assistant-panel')).not.toBeInTheDocument());
    expect(screen.queryByTestId('assistant-open')).not.toBeInTheDocument();
  });
});
