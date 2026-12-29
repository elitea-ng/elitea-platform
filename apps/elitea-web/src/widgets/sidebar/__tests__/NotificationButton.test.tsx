/**
 * NotificationButton.test.tsx — regression coverage for SHELL-013 (the
 * header-bell notification popover, unit "notification-button-composition-
 * gap"). Mounts `NotificationButton` through a minimal hand-built
 * `RouterProvider` tree (same technique as `routes/_shell/settings/
 * notifications.test.tsx` and `features/agents/api/useSelectedProjectId.
 * test.tsx`) plus a real `QueryClientProvider` (`features/notifications/ui/
 * NotificationListItem.test.tsx`'s own pattern) — no `@/app` import
 * anywhere, matching every other `widgets/sidebar/__tests__` file's
 * convention of staying below the `app/` layer even in tests.
 */
import type { ReactElement } from 'react';

import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import type { AnyRouter } from '@tanstack/react-router';

import CssBaseline from '@mui/material/CssBaseline';
import { ThemeProvider } from '@mui/material/styles';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { resetConfigForTests } from '@/shared/config/get-config';

import { server } from '../../../test/setup';
import { NotificationButton } from '../ui/NotificationButton';

const BASE = '/api/v2';
const LIST_PATH = `${BASE}/notifications/notifications/prompt_lib/:projectId`;
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const globals = globalThis as unknown as Record<string, unknown>;

interface RenderOptions {
  readonly personalProjectId?: string;
}

async function renderNotificationButton(options: RenderOptions = {}): Promise<AnyRouter> {
  const { personalProjectId } = options;
  const auth = {
    getUser: () => (personalProjectId === undefined ? undefined : { personal_project_id: personalProjectId }),
    getSelectedProjectId: () => undefined,
  };

  const rootRoute = createRootRoute();
  const homeRoute = createRoute({ getParentRoute: () => rootRoute, path: '/', component: () => <NotificationButton /> as ReactElement });
  const chatRoute = createRoute({ getParentRoute: () => rootRoute, path: '/chat', component: () => <div>chat-page</div> });
  const notificationsRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/notifications',
    component: () => <div>notifications-page</div>,
  });
  const routeTree = rootRoute.addChildren([homeRoute, chatRoute, notificationsRoute]);
  const router = createRouter({
    routeTree,
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth },
  });
  await router.load();

  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });

  render(
    <ThemeProvider
      theme={theme}
      defaultMode={DEFAULT_COLOR_SCHEME}
    >
      <CssBaseline />
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </ThemeProvider>,
  );
  return router;
}

/**
 * `meta: {}` (not omitted) matters: `LegacyNotificationMessage.tsx`
 * deliberately renders `null` when `meta === undefined` (its own doc
 * comment — a genuinely absent `meta` is treated as "nothing to render",
 * §3.6). Real API rows always carry a `meta` object; matching that here
 * (rather than the wire's field simply being absent) is what makes
 * `private_project_created`'s message text actually render, same as
 * `NotificationListItem.test.tsx`'s own manually-built fixtures.
 */
function wireNotification(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  const id = typeof overrides['id'] === 'string' ? overrides['id'] : '00000001-0000-4000-8001-000000000000';
  return {
    id,
    event_type: 'generic',
    created_at: '2026-01-01T00:00:00Z',
    is_seen: false,
    // Each row says something of its own, so no two of them are "equal events" that collapse into one.
    meta: { message: `Row ${id}` },
    ...overrides,
  };
}

let sse: TestEventSourceRegistry;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  // The live-push half is SSE now (issue #92): jsdom implements no
  // `EventSource`, so the double from `shared/api/sse/testing.ts` stands in
  // — and the runtime config has to actually resolve, since the hook builds
  // its stream URL from `vite_server_url`.
  sse = installTestEventSource();
  globals['elitea_ui_config'] = { vite_server_url: BASE, vite_base_uri: '/', vite_public_project_id: 'public-1' };
  resetConfigForTests();
});

afterEach(() => {
  resetGeneratedClient();
  sse.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
});

describe('NotificationButton — trigger + unread badge', () => {
  it('always renders the bell button, even before the badge query resolves', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    expect(screen.getByTestId('sidebar-notification-button')).toBeInTheDocument();
  });

  it('shows no unread dot when the on-mount badge query returns total: 0', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await waitFor(() => expect(screen.queryByTestId('sidebar-notification-unread-dot')).toBeNull());
  });

  it('shows the unread dot once the on-mount badge query returns a positive total', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 3 })));
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    expect(await screen.findByTestId('sidebar-notification-unread-dot')).toBeInTheDocument();
  });

  it('subscribes to the project-scoped SSE notifications stream on mount', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    expect(sse.getSources().map((source) => source.url)).toEqual([`${BASE}/notifications/events/prompt_lib/00000007-0000-4000-8001-000000000000`]);
  });

  it('flips the badge on immediately via a live "notifications_notify" SSE push', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    // Let the on-mount badge query genuinely SETTLE before firing the push
    // — `total: 0` renders identically to the component's own pre-settle
    // initial state, so asserting "no dot" alone (without first flushing
    // the query's own pending promise chain) proves nothing about whether
    // the query has actually resolved yet; a push fired before it settles
    // would legitimately race against that query's own (also `total: 0`)
    // response landing right after it, same as production (`data`'s
    // effect is always authoritative — see `NotificationButton.tsx`).
    await new Promise((resolve) => setTimeout(resolve, 0));
    await waitFor(() => expect(screen.queryByTestId('sidebar-notification-unread-dot')).toBeNull());
    act(() => {
      sse.emit('notifications_notify');
    });
    expect(await screen.findByTestId('sidebar-notification-unread-dot')).toBeInTheDocument();
  });

  /**
   * `notifications_ready` is the stream's "the durable list is ahead of
   * your cache" signal (the opening cursor handshake, and the substitute
   * the Go route sends for an oversized notification). It carries no
   * payload the UI can render, so its whole job is to invalidate the
   * notifications queries and let the authoritative refetch speak.
   */
  it('refetches the badge query on a "notifications_ready" SSE push', async () => {
    let total = 0;
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total })));
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await new Promise((resolve) => setTimeout(resolve, 0));
    await waitFor(() => expect(screen.queryByTestId('sidebar-notification-unread-dot')).toBeNull());

    total = 3;
    act(() => {
      sse.emit('notifications_ready');
    });
    expect(await screen.findByTestId('sidebar-notification-unread-dot')).toBeInTheDocument();
  });

  /*
   * DEFECT: a dead notifications stream had no fallback at all.
   *
   * `useNotificationsSSE` only wrote a `console.warn` on failure. Nothing
   * reopened the stream. This widget's own doc comment claimed the badge
   * "keeps working" off a polling query that did not exist. `refetchInterval`
   * appeared nowhere in the app. After a 429 from the per-principal admission
   * cap, the unread dot stopped changing until the window regained focus or
   * the widget remounted.
   *
   * This test asserts the WIRING, not the hook: the hook can report the stream
   * dead and the widget can still ignore it.
   */
  it('polls the badge query once every SSE reconnect attempt is spent', async () => {
    let listCalls = 0;
    server.use(
      http.get(LIST_PATH, () => {
        listCalls += 1;
        return HttpResponse.json({ rows: [], total: 0 });
      }),
    );
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await waitFor(() => expect(listCalls).toBe(1));

    vi.useFakeTimers();
    try {
      // Spend the shared 1/2/4/8 s ladder, then fail once more so the budget
      // is genuinely exhausted.
      for (const delay of [1_000, 2_000, 4_000, 8_000]) {
        act(() => {
          sse.fail();
        });
        await act(async () => {
          await vi.advanceTimersByTimeAsync(delay);
        });
      }
      act(() => {
        sse.fail();
      });

      await act(async () => {
        await vi.advanceTimersByTimeAsync(61_000);
      });
    } finally {
      vi.useRealTimers();
    }

    await waitFor(() => expect(listCalls).toBeGreaterThan(1));
  });

  it('opens no stream and still renders when there is no personal project to scope it to', async () => {
    const router = await renderNotificationButton({});
    expect(sse.getSources()).toHaveLength(0);
    expect(screen.getByTestId('sidebar-notification-button')).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/');
  });

  it('degrades gracefully in a runtime with no EventSource (no crash, badge still driven by the query)', async () => {
    sse.restore();
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 1 })));
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    expect(await screen.findByTestId('sidebar-notification-unread-dot')).toBeInTheDocument();
  });

  /**
   * R2 regression: a live push must not permanently ratchet the dot "on".
   * The old app recomputes `hasMessages` from EVERY fresh query response
   * (`NotificationButton.jsx:60-64`) — a live push only sets it `true`
   * optimistically in between. Reproduces the real-world trigger: a push
   * arrives, then "Mark all as read" invalidates + refetches the same
   * badge query, which reports `total: 0` again — the dot must clear.
   */
  it('clears the unread dot once a fresh query response reports total: 0, even after a live push set it optimistically (no one-way ratchet)', async () => {
    server.use(
      http.get(LIST_PATH, ({ request }) => {
        const limit = new URL(request.url).searchParams.get('limit');
        // Badge query (pageSize: 1) always reports 0 unread; popover query
        // (pageSize: 5) returns one unseen row so "Mark all as read" is
        // enabled and its mutation has something to invalidate/refetch.
        if (limit === '1') return HttpResponse.json({ rows: [], total: 0 });
        return HttpResponse.json({ rows: [wireNotification({ id: '00000001-0000-4000-8001-000000000000', is_seen: false })], total: 1 });
      }),
    );
    server.use(http.put(LIST_PATH, () => HttpResponse.json({})));

    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });

    // Let the on-mount badge query genuinely settle first (see the "flips
    // the badge on immediately" test above for why this matters).
    await new Promise((resolve) => setTimeout(resolve, 0));
    await waitFor(() => expect(screen.queryByTestId('sidebar-notification-unread-dot')).toBeNull());

    act(() => {
      sse.emit('notifications_notify');
    });
    expect(await screen.findByTestId('sidebar-notification-unread-dot')).toBeInTheDocument();

    await user.click(screen.getByTestId('sidebar-notification-button'));
    const markAllButton = await screen.findByText('Mark all as read');
    await user.click(markAllButton);

    await waitFor(() => expect(screen.queryByTestId('sidebar-notification-unread-dot')).toBeNull());
  });
});

describe('NotificationButton — no personal project (graceful fallback)', () => {
  it('navigates to /chat instead of opening the popover when personal_project_id is unavailable', async () => {
    const user = userEvent.setup();
    const router = await renderNotificationButton({});
    await user.click(screen.getByTestId('sidebar-notification-button'));
    await waitFor(() => expect(router.state.location.pathname).toBe('/chat'));
    expect(screen.queryByText('Mark all as read')).toBeNull();
  });
});

describe('NotificationButton — popover', () => {
  it('opens on click, showing up to POPOVER_PAGE_SIZE most-recent-unread rows via NotificationListItem', async () => {
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({ rows: [wireNotification({ id: '00000001-0000-4000-8001-000000000000' }), wireNotification({ id: '00000002-0000-4000-8001-000000000000', is_seen: true })], total: 2 }),
      ),
    );
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    expect(await screen.findAllByText(/^Row /)).toHaveLength(2);
    expect(screen.getByText('Mark all as read')).toBeInTheDocument();
    expect(screen.getByText('See all notifications')).toBeInTheDocument();
  });

  it('shows an empty state when there are no unread notifications', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    expect(await screen.findByText('No new notifications right now')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Mark all as read' })).toBeDisabled();
  });

  it('shows the same rows as one row with a count, with the plain title and no raw type', async () => {
    const signal = (n: number) =>
      wireNotification({
        id: `0000000${n}-0000-4000-8001-000000000000`,
        event_type: 'security_signal',
        created_at: new Date(Date.now() - n * 600_000).toISOString(),
        meta: { kind: 'signal', signal_type: 'platform.chain_broken', severity: 'critical', message: 'Critical security signal platform.chain_broken on the platform.' },
      });
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [signal(1), signal(2), signal(3), signal(4)], total: 4 })));
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    expect(await screen.findAllByTestId('notification-row')).toHaveLength(1);
    expect(screen.getByText('Audit chain check failed')).toBeInTheDocument();
    expect(screen.getByText(/4 times · last 10 minutes ago/)).toBeInTheDocument();
    expect(screen.queryByText(/chain_broken/)).toBeNull();
  });

  it('keeps the mark button and the action link in the row without hover or focus', async () => {
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [wireNotification({ event_type: 'personal_access_token_expiring', meta: { token_name: 'ci-token' } })],
          total: 1,
        }),
      ),
    );
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    const action = await screen.findByRole('link', { name: 'Manage tokens' });
    expect(action).toHaveAttribute('href', expect.stringContaining('/settings/tokens'));
    expect(screen.getByRole('button', { name: 'Mark as read' })).toBeVisible();
    const before = screen.getByTestId('notification-row').outerHTML;
    await user.hover(screen.getByTestId('notification-row'));
    expect(screen.getByRole('link', { name: 'Manage tokens' })).toBeVisible();
    expect(screen.getByTestId('notification-row').outerHTML).toBe(before);
  });

  it('marks the whole group read when its link is opened', async () => {
    let sent: unknown;
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({ rows: [wireNotification({ event_type: 'personal_access_token_expiring', meta: { token_name: 'ci' } })], total: 1 }),
      ),
      http.put(LIST_PATH, async ({ request }) => {
        sent = await request.json();
        return HttpResponse.json({});
      }),
    );
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    await user.click(await screen.findByRole('link', { name: 'Manage tokens' }));
    await waitFor(() => expect(sent).toMatchObject({ is_seen: true, ids: ['00000001-0000-4000-8001-000000000000'] }));
  });

  it('shows an error with a retry, not an empty list, when the read fails', async () => {
    server.use(http.get(LIST_PATH, () => new HttpResponse('404 page not found', { status: 404 })));
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    expect(await screen.findByRole('alert')).toHaveTextContent('The requested resource was not found!');
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
    expect(screen.queryByText('No new notifications right now')).toBeNull();
  });

  it('asks for every notification, not only the unread ones, under All', async () => {
    const seen: (string | null)[] = [];
    server.use(
      http.get(LIST_PATH, ({ request }) => {
        const url = new URL(request.url);
        if (url.searchParams.get('limit') === '100') seen.push(url.searchParams.get('only_new'));
        return HttpResponse.json({ rows: [], total: 0 });
      }),
    );
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    await waitFor(() => expect(seen).toEqual(['true']));
    await user.click(screen.getByRole('tab', { name: 'All' }));
    await waitFor(() => expect(seen.at(-1)).toBeNull());
    expect(await screen.findByText('No notifications yet')).toBeInTheDocument();
  });

  it('"Mark all as read" fires the bulk-mark-seen mutation with ids: "all"', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [wireNotification()], total: 1 })));
    let sentBody: unknown;
    server.use(
      http.put(LIST_PATH, async ({ request }) => {
        sentBody = await request.json();
        return HttpResponse.json({});
      }),
    );
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    const markAllButton = await screen.findByText('Mark all as read');
    await user.click(markAllButton);
    await waitFor(() => expect(sentBody).toEqual({ ids: 'all', is_seen: true }));
  });

  it('disables "Mark all as read" when every visible row is already seen', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [wireNotification({ is_seen: true })], total: 1 })));
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    expect(await screen.findByText('Mark all as read')).toBeDisabled();
  });

  it('"See all notifications" navigates to /notifications and closes the popover', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [wireNotification()], total: 1 })));
    const user = userEvent.setup();
    const router = await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    const viewAllButton = await screen.findByText('See all notifications');
    await user.click(viewAllButton);
    await waitFor(() => expect(router.state.location.pathname).toBe('/notifications'));
    await waitFor(() => expect(screen.queryByText('See all notifications')).toBeNull());
  });

  it('the close button in the popover header closes it', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [wireNotification()], total: 1 })));
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));
    await screen.findByText('Notifications');
    await user.click(screen.getByRole('button', { name: 'Close notifications' }));
    await waitFor(() => expect(screen.queryByText('See all notifications')).toBeNull());
  });
});

/**
 * Issue 940/A4 — ELITEA-0747/0748. The popover used to show a fixed top-5
 * with no scroll handler at all; it now pages through the real API on
 * scroll via `useNotificationsInfiniteList`.
 *
 * `MESSAGE_TEXT` renders identically for every row (`wireNotification`'s
 * fixed `event_type`), so `findAllByText(MESSAGE_TEXT)` is this suite's row
 * counter throughout — one assertion, reused, rather than asserting on ids
 * `NotificationListItem` may not even expose as text.
 */
describe('NotificationButton — popover infinite scroll (issue 940/A4)', () => {
  const MESSAGE_TEXT = /^Row /;

  function makeGroup(startId: string, count: number): Record<string, unknown>[] {
    return Array.from({ length: count }, (_, index) => wireNotification({ id: startId + index }));
  }

  /** Forces the scroll-area `Box` to report "at the bottom" — jsdom never computes real layout metrics. */
  function scrollToBottom(scrollArea: HTMLElement): void {
    Object.defineProperty(scrollArea, 'scrollHeight', { value: 1000, configurable: true });
    Object.defineProperty(scrollArea, 'clientHeight', { value: 300, configurable: true });
    Object.defineProperty(scrollArea, 'scrollTop', { value: 690, configurable: true });
    fireEvent.scroll(scrollArea);
  }

  it('ELITEA-0748: appends the next group below the first on scroll, without replacing it, and stops after the last partial group', async () => {
    const offsetsRequested: string[] = [];
    server.use(
      http.get(LIST_PATH, ({ request }) => {
        const url = new URL(request.url);
        const offset = url.searchParams.get('offset');
        // The bell's own unread-badge query (`pageSize: 1`) also hits this
        // route at `offset=0`; only the popover's own `limit=100` requests
        // are the ones this test is about.
        if (url.searchParams.get('limit') !== '100') return HttpResponse.json({ rows: [], total: 0 });
        offsetsRequested.push(offset ?? '');
        if (offset === '0') return HttpResponse.json({ rows: makeGroup('00000001-0000-4000-8001-000000000000', 100), total: 102 });
        if (offset === '100') return HttpResponse.json({ rows: makeGroup('00000021-0000-4000-8001-000000000000', 2), total: 22 });
        return HttpResponse.json({ rows: [], total: 22 });
      }),
    );
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });
    await user.click(screen.getByTestId('sidebar-notification-button'));

    // Group 1: 100 rows, nothing more loaded yet.
    await waitFor(() => expect(screen.getAllByText(MESSAGE_TEXT)).toHaveLength(100));

    scrollToBottom(screen.getByTestId('sidebar-notification-scroll-area'));

    // Group 2 (the last, partial one) APPENDS — group 1's 100 rows are still
    // on screen, not replaced (ELITEA-0748's own core assertion).
    await waitFor(() => expect(screen.getAllByText(MESSAGE_TEXT)).toHaveLength(102));
    expect(screen.queryByText('No new notifications right now')).toBeNull();

    // A further scroll past the last group must not fire a third request —
    // `hasNextPage` is false once every row is accounted for against `total`.
    scrollToBottom(screen.getByTestId('sidebar-notification-scroll-area'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(offsetsRequested).toEqual(['0', '100']);
  });

  it('ELITEA-0747: resets to the first group on close and reopen, and can page again from there', async () => {
    const offsetsRequested: string[] = [];
    server.use(
      http.get(LIST_PATH, ({ request }) => {
        const url = new URL(request.url);
        const offset = url.searchParams.get('offset');
        if (url.searchParams.get('limit') !== '100') return HttpResponse.json({ rows: [], total: 0 });
        offsetsRequested.push(offset ?? '');
        if (offset === '0') return HttpResponse.json({ rows: makeGroup('00000001-0000-4000-8001-000000000000', 100), total: 105 });
        if (offset === '100') return HttpResponse.json({ rows: makeGroup('00000021-0000-4000-8001-000000000000', 5), total: 25 });
        return HttpResponse.json({ rows: [], total: 25 });
      }),
    );
    const user = userEvent.setup();
    await renderNotificationButton({ personalProjectId: '00000007-0000-4000-8001-000000000000' });

    await user.click(screen.getByTestId('sidebar-notification-button'));
    await waitFor(() => expect(screen.getAllByText(MESSAGE_TEXT)).toHaveLength(100));
    scrollToBottom(screen.getByTestId('sidebar-notification-scroll-area'));
    await waitFor(() => expect(screen.getAllByText(MESSAGE_TEXT)).toHaveLength(105));

    await user.click(screen.getByRole('button', { name: 'Close notifications' }));
    await waitFor(() => expect(screen.queryByText('See all notifications')).toBeNull());

    // Reopen: no stale, already-accumulated 25 rows — back to group 1 alone,
    // exactly like the very first open of the session.
    await user.click(screen.getByTestId('sidebar-notification-button'));
    await waitFor(() => expect(screen.getAllByText(MESSAGE_TEXT)).toHaveLength(100));
    expect(offsetsRequested).toEqual(['0', '100', '0']);

    // And scrolling still loads the next group correctly post-reopen.
    scrollToBottom(screen.getByTestId('sidebar-notification-scroll-area'));
    await waitFor(() => expect(screen.getAllByText(MESSAGE_TEXT)).toHaveLength(105));
  });
});
