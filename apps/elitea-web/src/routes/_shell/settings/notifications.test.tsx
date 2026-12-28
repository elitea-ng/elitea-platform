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
 * `/settings/notifications` — rather than the app's real generated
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
 * `/settings/notifications` through the real `routeTree` and awaiting
 * `router.state.status === 'idle'` lands on `/settings/model-configuration`
 * with `/_shell/settings/notifications` never even appearing in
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
import { spacingStep } from '@/shared/ui/lib/testTheme';

import { rulesOf } from '../../../test/rulesOf';
import { server } from '../../../test/setup';
import { NotificationsPage } from '@/routes/-pages/Notifications';
import { testTimeout } from '@/test/timeouts';

const BASE = '/api/v2';
const LIST_PATH = `${BASE}/notifications/notifications/prompt_lib/:projectId`;

const rootRoute = createRootRoute();
const notificationsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/settings/notifications',
  component: NotificationsPage,
});
const testRouteTree = rootRoute.addChildren([notificationsRoute]);

function mountAt(auth: AuthContext, search = '') {
  const history = createMemoryHistory({ initialEntries: [`/settings/notifications${search}`] });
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

describe('finding 2 — pagination, page size, sort and search are all reachable', () => {
  it('sends a real page/pageSize/sort/search on user interaction, not just page 0 defaults', async () => {
    const capturedUrls: string[] = [];
    server.use(
      http.get(LIST_PATH, ({ request }) => {
        capturedUrls.push(request.url);
        return HttpResponse.json({
          rows: [{ id: '00000001-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-01T00:00:00Z', is_seen: true }],
          // Three pages at the default 50 a page, so "Next page" is live. At
          // the old default of 20 a page, 40 rows was two pages; at 50 it is
          // one, and the arrow this test clicks would be correctly disabled.
          total: 120,
        });
      }),
    );

    mountAt(authWith('personal-1', 'other-project'));

    await waitFor(() => expect(capturedUrls.length).toBeGreaterThan(0));
    const initial = new URL(capturedUrls[0]!);
    expect(initial.searchParams.get('offset')).toBe('0');
    // 50, the reference's own opening page size (`NotificationCenter.jsx:22-25`)
    // and what a live deployment's footer reads. This app opened on 20.
    expect(initial.searchParams.get('limit')).toBe('50');
    expect(initial.searchParams.get('sort_by')).toBe('created_at');
    expect(initial.searchParams.get('sort_order')).toBe('desc');

    const user = userEvent.setup();

    // Pagination past page 0.
    await user.click(await screen.findByRole('button', { name: /next page/i }));
    await waitFor(() => {
      expect(new URL(capturedUrls.at(-1)!).searchParams.get('offset')).toBe('50');
    });

    // A non-default page size.
    const pageSizeCombobox = screen.getAllByRole('combobox').at(-1)!;
    await user.click(pageSizeCombobox);
    await user.click(await screen.findByRole('option', { name: '10' }));
    await waitFor(() => {
      const last = new URL(capturedUrls.at(-1)!);
      expect(last.searchParams.get('limit')).toBe('10');
      expect(last.searchParams.get('offset')).toBe('0');
    });

    // Sorting — through the COLUMN HEADER now, not a "Sort by" dropdown.
    // Production has no such dropdown; the Type and Date & Time headers are
    // the sort control, and a new column starts ascending.
    await user.click(screen.getByRole('button', { name: 'Type' }));
    await waitFor(() => {
      const last = new URL(capturedUrls.at(-1)!);
      expect(last.searchParams.get('sort_by')).toBe('event_type');
      expect(last.searchParams.get('sort_order')).toBe('asc');
    });

    // A second click on the same column flips it.
    await user.click(screen.getByRole('button', { name: 'Type' }));
    await waitFor(() => {
      expect(new URL(capturedUrls.at(-1)!).searchParams.get('sort_order')).toBe('desc');
    });

    // Search. The placeholder is pinned because `e2e/journeys/settings/
    // settings.notifications.spec.ts` locates this box by it, and because it
    // is the reference's own copy (`NotificationTableToolbar.jsx:45` passes
    // `placeholder="Search"`; this port had invented a longer one). A rename
    // now fails here rather than in a browser run.
    expect(screen.getByRole('textbox', { name: /search/i })).toHaveAttribute('placeholder', 'Search');
    await user.type(screen.getByRole('textbox', { name: /search/i }), 'billing');
    await waitFor(
      () => {
        expect(new URL(capturedUrls.at(-1)!).searchParams.get('search')).toBe('billing');
      },
      { timeout: 3000 },
    );
  }, testTimeout(20000));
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
    await user.click(await screen.findByRole('checkbox', { name: 'Select all' }));
    const markButton = await screen.findByRole('button', { name: 'Mark selected as read' });
    await user.click(markButton);

    await waitFor(() => expect(capturedBodies).toHaveLength(1));
    expect(capturedBodies[0]).toMatchObject({ is_seen: true, ids: ['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000'] });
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
    await user.click(await screen.findByRole('checkbox', { name: 'Select all' }));
    const markButton = await screen.findByRole('button', { name: 'Mark selected as unread' });
    await user.click(markButton);

    await waitFor(() => expect(capturedBodies).toHaveLength(1));
    expect(capturedBodies[0]).toMatchObject({ is_seen: false, ids: ['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000'] });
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
    await user.click(await screen.findByRole('checkbox', { name: 'Select all' }));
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
    await user.click(await screen.findByRole('checkbox', { name: 'Select all' }));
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
    await user.click(await screen.findByRole('checkbox', { name: 'Select all' }));
    await user.click(await screen.findByTestId('notification-mark-toggle-button'));

    expect(await screen.findByText('The action could not be completed.')).toBeInTheDocument();
    expect(screen.getByTestId('notification-mark-toggle-button')).toBeEnabled();
  });

  it('addresses one row checkbox and one row message by test id', async () => {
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

    expect(await screen.findByTestId('notification-table-body')).toBeInTheDocument();
    expect(screen.getByTestId('notification-checkbox-00000002-0000-4000-8001-000000000000')).toBeInTheDocument();
    expect(screen.getAllByTestId('notification-message-text')).toHaveLength(2);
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

    // COPY-483 — NotificationTableToolbar.jsx. The mark button names the
    // action it would take, so the selection decides which of the two
    // strings is on screen.
    const user = userEvent.setup();
    expect(await screen.findByText('Notifications Center')).toBeInTheDocument();
    expect(screen.getByPlaceholderText('Search')).toBeInTheDocument();
    expect(screen.getByTestId('notification-mark-toggle-button')).toHaveTextContent('Mark selected as unread');
    await user.click(await screen.findByRole('checkbox', { name: 'Select all' }));
    expect(screen.getByTestId('notification-mark-toggle-button')).toHaveTextContent('Mark selected as read');

    // COPY-482 — NotificationTable.jsx column headers
    for (const column of ['Type', 'Notification', 'Date & Time']) {
      expect(await screen.findByText(column)).toBeInTheDocument();
    }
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
            { id: '00000011-0000-4000-8001-000000000000', event_type: 'chat_user_added', created_at: '2026-01-02T00:00:00Z', is_seen: false },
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

    const rows = await screen.findAllByTestId('notifications-table-row');
    expect(rows[1]).toHaveAttribute('data-highlighted', 'true');
    expect(rows[0]).not.toHaveAttribute('data-highlighted');
  });

  it.each(['?notification=999', '?notification=abc'])('changes nothing for %s', async (search) => {
    serveRows();
    mountAt(authWith('personal-1', 'other'), search);

    const rows = await screen.findAllByTestId('notifications-table-row');
    for (const row of rows) expect(row).not.toHaveAttribute('data-highlighted');
  });
});

describe('spacing from the theme', () => {
  afterEach(() => {
    vi.unstubAllEnvs();
  });

  // The row of the switch is the element before the list, in the browser and on the desktop.
  it.each(['test', 'desktop'])('spaces the switch row and the list on the spacing scale (mode %s)', async (mode) => {
    vi.stubEnv('MODE', mode);
    server.use(http.get(LIST_PATH, () => HttpResponse.json({ rows: [], total: 0 })));
    mountAt(authWith('personal-1', 'other-project'));

    const list = (await screen.findByText('No notifications yet')).parentElement as HTMLElement;
    const css = getComputedStyle(list);
    expect([css.paddingTop, css.paddingBottom]).toEqual([spacingStep(2), spacingStep(2)]);
    expect([css.paddingLeft, css.paddingRight]).toEqual([spacingStep(3), spacingStep(3)]);
    expect(screen.queryByTestId('settings-system-notifications') !== null).toBe(mode === 'desktop');
    const row = rulesOf(list.previousElementSibling as HTMLElement);
    expect(row).toContain(`padding-inline: ${spacingStep(3)}`);
    expect(row).toContain(`padding-block: ${spacingStep(1.5)}`);
  });
});
