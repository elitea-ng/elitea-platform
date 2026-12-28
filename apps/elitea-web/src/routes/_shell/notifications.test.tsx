/**
 * notifications.test.tsx — regression coverage for the three confirmed
 * adversarial-review findings on ROUTE-062 (cluster A11-api-model):
 *
 *  1. The list/bulk-action fetches must scope to `personal_project_id`, not
 *     the currently-selected team/workspace project.
 *  2. The list query must actually reach page > 0, a non-default page size,
 *     a non-default sort, and a search term — not just accept them as
 *     params (`useNotificationsList` already did; this route previously
 *     never supplied them).
 *  3. The bulk mark-toggle must send `is_seen:true` OR `is_seen:false`
 *     depending on whether the selection contains an unread row, not
 *     always `true`.
 *
 * Mounts `NotificationsPage` (exported for exactly this reason, mirroring
 * `tokens.tsx`'s `PersonalTokensPage`) through a MINIMAL, hand-built
 * `RouterProvider` tree — a bare root route + one child at
 * `/notifications` — rather than the app's real generated
 * `routeTree.gen.ts`. This is deliberate, not a shortcut: the real tree
 * routes this path through `_shell/settings/settings-layout.tsx`, which
 * renders `shared/ui/settings/SettingsRedirect.tsx` as a sibling of the
 * tab `<Outlet/>`. That component's `shouldRedirect` computation
 * (`if (!tab) return true`) reads `useParams({ strict: false }).tab`, but
 * NONE of the explicit per-tab leaf routes (`notifications.tsx`,
 * `secrets.tsx`, `model-configuration.tsx`, …) declare a `$tab` param —
 * only the `$tab.tsx` catch-all does — so `tab` is `undefined` for every
 * one of them and `SettingsRedirect` fires a `replace: true` navigation
 * back to `/settings/model-configuration` shortly after ANY of them
 * mounts. Confirmed directly (see this fix's final report): mounting
 * `/notifications` through the real `routeTree` and awaiting
 * `router.state.status === 'idle'` lands on `/settings/model-configuration`
 * with `/_shell/notifications` never even appearing in
 * `router.state.matches`. `src/routes/__tests__/settingsLayout.test.tsx`'s
 * existing per-tab assertions don't observe this because `waitFor` resolves
 * on the FIRST passing check (the pre-redirect paint) and never polls again
 * — they are not proof the redirect doesn't happen, only that this specific
 * timing race isn't hit. `SettingsRedirect.tsx` is entirely outside this
 * cluster's file scope (owned by whichever unit built `settings-layout.tsx`
 * — A9, per the workspace's own unit map), so it is NOT touched here; this
 * doc comment plus the final report are the handoff. A minimal route tree
 * that never mounts `SettingsLayout`/`SettingsRedirect` at all is the
 * correct way to keep THIS unit's regression coverage independent of a bug
 * in a file this cluster may not edit.
 */
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { AuthContext, RouterContext } from '@/app/router-context';
import { AppProviders } from '@/app/providers/AppProviders';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../test/setup';
import { NotificationsPage } from '@/routes/-pages/Notifications';
import { testTimeout } from '@/test/timeouts';

/** The ids of a bulk-write body, in order. */
function sortedIds(body: unknown): string[] {
  return [...((body as { ids: string[] }).ids)].sort();
}

const BASE = '/api/v2';
const LIST_PATH = `${BASE}/notifications/notifications/prompt_lib/:projectId`;

const rootRoute = createRootRoute();
const notificationsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/notifications',
  component: NotificationsPage,
});
const testRouteTree = rootRoute.addChildren([notificationsRoute]);

function mountAt(auth: AuthContext, search = '') {
  const history = createMemoryHistory({ initialEntries: [`/notifications${search}`] });
  const router = createRouter({ routeTree: testRouteTree, history, context: { auth } satisfies RouterContext });
  render(
    <AppProviders>
      <RouterProvider router={router} />
    </AppProviders>,
  );
  return router;
}

function authWith(personalProjectId: string, selectedProjectId: string): AuthContext {
  return {
    getUser: () => ({ id: 'u1', personal_project_id: personalProjectId, permissions: [], publicPermissions: [] }),
    getSelectedProjectId: () => selectedProjectId,
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
  resetGeneratedClient();
});

describe('finding 1 — personal-project scoping', () => {
  it('fetches the list against personal_project_id, not the currently-selected project', async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(LIST_PATH, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({ rows: [], total: 0 });
      }),
    );

    mountAt(authWith('personal-42', 'selected-99'));

    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));
    expect(capturedUrls[0]).toContain('/notifications/notifications/prompt_lib/personal-42');
    expect(capturedUrls[0]).not.toContain('selected-99');
  });
});

describe('finding 2 — filters, search and more rows are all reachable', () => {
  it('sends a real offset, an unread-only filter and a search term on user interaction, not just the defaults', async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(LIST_PATH, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({
          rows: [{ id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: true }],
          // Four pages at 100 a page, so "Show more" is live.
          total: 320,
        });
      }),
    );

    mountAt(authWith('personal-1', 'other-project'));

    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));
    const initial = new URL(capturedUrls[0]!);
    expect(initial.searchParams.get('offset')).toBe('0');
    expect(initial.searchParams.get('limit')).toBe('100');
    expect(initial.searchParams.get('sort_by')).toBe('created_at');
    expect(initial.searchParams.get('sort_order')).toBe('desc');
    expect(initial.searchParams.get('only_new')).toBeNull();

    const user = userEvent.setup();

    await user.click(await screen.findByRole('button', { name: 'Show more' }));
    await waitFor(() => expect(new URL(capturedUrls.at(-1)!).searchParams.get('offset')).toBe('100'));

    await user.click(screen.getByRole('tab', { name: 'Unread' }));
    await waitFor(() => expect(new URL(capturedUrls.at(-1)!).searchParams.get('only_new')).toBe('true'));

    // The placeholder is pinned because the journeys locate the box by it.
    expect(screen.getByRole('textbox', { name: /search/i })).toHaveAttribute('placeholder', 'Search');
    await user.type(screen.getByRole('textbox', { name: /search/i }), 'billing');
    await waitFor(() => expect(new URL(capturedUrls.at(-1)!).searchParams.get('search')).toBe('billing'), { timeout: 3000 });
  }, testTimeout(20000));

  it('says which notifications the page shows, so a selected project is not assumed', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    mountAt(authWith('personal-1', 'other-project'));
    expect(await screen.findByText(/from every project and from the platform/)).toBeInTheDocument();
  });
});

/**
 * Issue 413 — a failed list read must not render as an empty inbox.
 *
 * The notifications route was unregistered on every OIDC-only deployment, so
 * the list request answered 404. `data` stayed undefined, `rows` stayed empty
 * and `isFetching` settled false, so the screen rendered "No notifications
 * yet" and the reader saw a healthy, empty inbox. That is why the missing
 * route survived a clean-database walk of the UI.
 *
 * Both cases below are needed. The first proves the failure is shown. The
 * second proves the empty state still works, so the first is not passing on a
 * component that shouts "error" at everything.
 */
describe('issue 413 — a failed list read renders as an error, not as an empty list', () => {
  it('shows the failure and suppresses the empty state when the list request answers 404', async () => {
    server.use(http.get(LIST_PATH, () => new HttpResponse('404 page not found', { status: 404 })));

    mountAt(authWith('personal-1', 'other-project'));

    // The exact copy `shared/lib/http-error.ts` builds for a 404.
    expect(await screen.findByRole('alert', {}, { timeout: 10_000 })).toHaveTextContent(
      'The requested resource was not found!',
    );
    expect(screen.queryByText('No notifications yet')).not.toBeInTheDocument();
  }, testTimeout(15000));

  it('still shows the empty state when the list request succeeds with no rows', async () => {
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));

    mountAt(authWith('personal-1', 'other-project'));

    expect(await screen.findByText('No notifications yet')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });
});

describe('finding 3 — bulk mark-toggle sends the correct isSeen', () => {
  it('sends isSeen:true when the selection contains an unread row, and labels the button "Mark selected as read"', async () => {
    const capturedBodies: unknown[] = [];
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [
            { id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: false },
            { id: '00000002-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-02T00:00:00Z', is_seen: true },
          ],
          total: 2,
        }),
      ),
      http.put(LIST_PATH, async ({ request }) => {
        capturedBodies.push(await request.json());
        return HttpResponse.json({});
      }),
    );

    mountAt(authWith('personal-1', 'other-project'));

    const user = userEvent.setup();
    await user.click(await screen.findByRole('checkbox', { name: 'Select all shown' }));
    const markButton = await screen.findByRole('button', { name: 'Mark selected as read' });
    await user.click(markButton);

    await waitFor(() => expect(capturedBodies).toHaveLength(1));
    expect(capturedBodies[0]).toMatchObject({ is_seen: true });
    expect(sortedIds(capturedBodies[0])).toEqual(['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000']);
  });

  it('sends isSeen:false when every selected row is already read, and labels the button "Mark selected as unread"', async () => {
    const capturedBodies: unknown[] = [];
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [
            { id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: true },
            { id: '00000002-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-02T00:00:00Z', is_seen: true },
          ],
          total: 2,
        }),
      ),
      http.put(LIST_PATH, async ({ request }) => {
        capturedBodies.push(await request.json());
        return HttpResponse.json({});
      }),
    );

    mountAt(authWith('personal-1', 'other-project'));

    const user = userEvent.setup();
    await user.click(await screen.findByRole('checkbox', { name: 'Select all shown' }));
    const markButton = await screen.findByRole('button', { name: 'Mark selected as unread' });
    await user.click(markButton);

    await waitFor(() => expect(capturedBodies).toHaveLength(1));
    expect(capturedBodies[0]).toMatchObject({ is_seen: false });
    expect(sortedIds(capturedBodies[0])).toEqual(['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000']);
  });

  /**
   * Parity, issue 841. The reference confirms a bulk delete through
   * `DeleteEntityButton` (`NotificationTableToolbar.jsx:63-73`) and toasts
   * every outcome of both bulk actions (`NotificationTable.jsx:145-185`).
   * This page deleted on the first click, reported nothing, and cleared the
   * selection before the request resolved.
   */
  it('asks before it deletes, and sends nothing when the reader cancels', async () => {
    const deleteBodies: unknown[] = [];
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [{ id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: false }],
          total: 1,
        }),
      ),
      http.delete(LIST_PATH, async ({ request }) => {
        deleteBodies.push(await request.json());
        return HttpResponse.json({});
      }),
    );

    mountAt(authWith('personal-1', 'other-project'));

    const user = userEvent.setup();
    await user.click(await screen.findByRole('checkbox', { name: 'Select all shown' }));
    await user.click(await screen.findByTestId('notification-delete-button'));

    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(deleteBodies).toHaveLength(0);

    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(deleteBodies).toHaveLength(0);
  });

  it('deletes on confirmation and reports the result', async () => {
    const deleteBodies: unknown[] = [];
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [{ id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: false }],
          total: 1,
        }),
      ),
      http.delete(LIST_PATH, async ({ request }) => {
        deleteBodies.push(await request.json());
        return HttpResponse.json({});
      }),
    );

    mountAt(authWith('personal-1', 'other-project'));

    const user = userEvent.setup();
    await user.click(await screen.findByRole('checkbox', { name: 'Select all shown' }));
    await user.click(await screen.findByTestId('notification-delete-button'));
    await user.click(await screen.findByRole('button', { name: /^Delete$/ }));

    await waitFor(() => expect(deleteBodies).toHaveLength(1));
    expect(deleteBodies[0]).toMatchObject({ ids: ['00000001-0000-4000-8001-000000000000'] });
    expect(await screen.findByText('The selected notifications have been successfully deleted.')).toBeInTheDocument();
  });

  /**
   * A refused mutation must not read as a successful one. The selection
   * stays, so the reader can try again on the same rows.
   */
  it('reports a refused mark-read and keeps the selection', async () => {
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [{ id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: false }],
          total: 1,
        }),
      ),
      http.put(LIST_PATH, () => HttpResponse.json({ error: 'nope' }, { status: 500 })),
    );

    mountAt(authWith('personal-1', 'other-project'));

    const user = userEvent.setup();
    await user.click(await screen.findByRole('checkbox', { name: 'Select all shown' }));
    await user.click(await screen.findByTestId('notification-mark-toggle-button'));

    expect(await screen.findByText('The action could not be completed.')).toBeInTheDocument();
    expect(screen.getByTestId('notification-mark-toggle-button')).toBeEnabled();
  });

  it('addresses one row checkbox and one row by test id', async () => {
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [
            { id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: false },
            { id: '00000002-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-02T00:00:00Z', is_seen: true },
          ],
          total: 2,
        }),
      ),
    );

    mountAt(authWith('personal-1', 'other-project'));

    expect(await screen.findAllByTestId('notification-row')).toHaveLength(2);
    expect(screen.getByTestId('notification-checkbox-00000002-0000-4000-8001-000000000000')).toBeInTheDocument();
  });

  it('shows equal events as one row with a count, and marking it read sends every id', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [1, 2, 3, 4].map((n) => ({
            id: `0000000${n}-0000-4000-8001-000000000000`,
            event_type: 'security_signal',
            created_at: new Date(Date.now() - n * 600_000).toISOString(),
            is_seen: false,
            meta: { kind: 'signal', signal_type: 'platform.chain_broken', severity: 'critical', message: 'Critical security signal platform.chain_broken on the platform.' },
          })),
          total: 4,
        }),
      ),
      http.put(LIST_PATH, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({});
      }),
    );

    mountAt(authWith('personal-1', 'other-project'));

    expect(await screen.findAllByTestId('notification-row')).toHaveLength(1);
    expect(screen.getByText('Audit chain check failed')).toBeInTheDocument();
    expect(screen.getByText(/4 times · last 10 minutes ago/)).toBeInTheDocument();
    expect(screen.queryByText(/chain_broken/)).not.toBeInTheDocument();

    await userEvent.setup().click(screen.getByRole('button', { name: 'Mark as read' }));
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0]).toMatchObject({ is_seen: true });
    expect(sortedIds(bodies[0])).toEqual([1, 2, 3, 4].map((n) => `0000000${n}-0000-4000-8001-000000000000`));
  });

  /**
   * Manifest COPY-482 / COPY-483 — the strings this screen shares with
   * `NotificationTable.jsx` and `NotificationTableToolbar.jsx`, asserted
   * verbatim (issue 841).
   *
   * COPY-482 stays `in-progress` on purpose. Its fourth string is the empty
   * state, which the reference writes "No notifications" and this app
   * writes "No notifications yet". Journey J31b asserts the longer form as
   * its anti-oracle — it proves the error branch is on screen and the empty
   * branch is not — so the two must change together, and that is not this
   * change.
   */
  it('renders the reference toolbar and column strings verbatim', async () => {
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [{ id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: false }],
          total: 1,
        }),
      ),
    );

    mountAt(authWith('personal-1', 'other-project'));

    // The mark button names the action it would take, so the selection
    // decides which of the two strings is on screen.
    const user = userEvent.setup();
    expect(await screen.findByPlaceholderText('Search')).toBeInTheDocument();
    // Nothing selected: no bulk bar, only the select-all box.
    expect(screen.queryByTestId('notification-mark-toggle-button')).not.toBeInTheDocument();
    expect(screen.queryByTestId('notification-delete-button')).not.toBeInTheDocument();
    await user.click(await screen.findByRole('checkbox', { name: 'Select all shown' }));
    expect(screen.getByTestId('notification-mark-toggle-button')).toHaveTextContent('Mark selected as read');
    await user.click(screen.getByRole('checkbox', { name: 'Select all shown' }));
    expect(screen.queryByTestId('notification-mark-toggle-button')).not.toBeInTheDocument();
  });
});

describe('E5.8 follow-up — ?notification=<id> highlights the pushed row', () => {
  function serveRows() {
    // jsdom has no layout, so no `scrollIntoView`; the page calls it on the pushed row.
    Object.defineProperty(Element.prototype, 'scrollIntoView', { configurable: true, value: vi.fn() });
    server.use(
      http.get(LIST_PATH, () =>
        HttpResponse.json({
          rows: [
            { id: '00000011-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-02T00:00:00Z', is_seen: true },
            { id: '00000010-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: false },
          ],
          total: 2,
        }),
      ),
    );
  }

  it('marks the row that is on the loaded page', async () => {
    serveRows();
    mountAt(authWith('personal-1', 'other'), '?notification=00000010-0000-4000-8001-000000000000');

    const rows = await screen.findAllByTestId('notification-row');
    expect(rows[1]).toHaveAttribute('data-highlighted', 'true');
    expect(rows[0]).not.toHaveAttribute('data-highlighted');
  });

  it.each(['?notification=999', '?notification=abc'])('changes nothing for %s', async (search) => {
    serveRows();
    mountAt(authWith('personal-1', 'other'), search);

    const rows = await screen.findAllByTestId('notification-row');
    for (const row of rows) expect(row).not.toHaveAttribute('data-highlighted');
  });
});

describe('the switches above the feed', () => {
  afterEach(() => {
    vi.unstubAllEnvs();
  });

  // The system-notices switch is the desktop's; the browser has web push instead.
  it.each(['test', 'desktop'])('shows the switch row for the build (mode %s)', async (mode) => {
    vi.stubEnv('MODE', mode);
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    mountAt(authWith('personal-1', 'other-project'));

    await screen.findByText('No notifications yet');
    expect(screen.queryByTestId('settings-system-notifications') !== null).toBe(mode === 'desktop');
  });
});
