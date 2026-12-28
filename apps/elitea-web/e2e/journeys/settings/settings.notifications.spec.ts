/**
 * Journey 31: the notification centre (/notifications) reads its list from the server
 * (#413).
 *
 * WHY THIS JOURNEY EXISTS
 *
 * `GET /api/v2/notifications/notifications/prompt_lib/{projectID}` answered
 * chi's default 404 on this stack. `services/elitea-main/cmd/elitea-main/
 * main.go` composed the route only inside the `authEnabled`
 * (`ELITEA_AUTH_CONFIG_FILE`) block, and this stack authenticates through the
 * OIDC session cookie instead. `internal/api/production_router.go` registers
 * the path only when `cfg.CurrentNotifications != nil`, so no path existed.
 *
 * Nothing caught it. The screen turned the 404 into "No notifications yet", so
 * the notification centre looked like a healthy, empty inbox on every clean
 * database. The resolver test for the four `models.notifications` permissions
 * still passed, because the grants were never the problem.
 *
 * The two tests below are a pair, and neither one alone is enough.
 *
 *  - J31a proves the SCREEN'S OWN request reaches a registered route. It reads
 *    the response the page issues, not one the test builds, so it fails the
 *    moment the composition regresses.
 *  - J31b proves a failed read no longer looks like an empty inbox. Without
 *    it, J31a's oracle can rot back into the same blind spot: a route that
 *    404s again would still render a clean screen.
 *
 * NO `checkA11y` HERE, deliberately. The claim under test is an HTTP status
 * and one text branch. An unrelated axe rule turning red would report a route
 * defect that does not exist.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';

/**
 * The toolbar's search box, and the addressable proof that the page chrome is
 * present (the title is the shell's breadcrumb, not part of the page).
 *
 * `Search`, EXACT — not `Search notifications…`. The screen was rebuilt to
 * match production, whose `NotificationTableToolbar.jsx:45` passes
 * `placeholder="Search"`; the longer string was this port's invention.
 * `exact` keeps a longer placeholder from passing as this one.
 */
const searchBox = (page: import('@playwright/test').Page) =>
  page.getByPlaceholder('Search', { exact: true });

/** Every list read, for any project id — the page picks the id itself. */
const LIST_PATH_PREFIX = '/api/v2/notifications/notifications/prompt_lib/';

/** `page.route` glob for the same set of URLs. */
const LIST_GLOB = '**/api/v2/notifications/notifications/prompt_lib/**';

/**
 * Navigate into the shell, WAIT FOR THE ROUTER TO COMMIT the location, and
 * assert it left the URL alone. Same helper, and the same
 * `stripSearchParams` reason, as `settings.tokens.spec.ts` documents.
 */
async function gotoSettled(page: import('@playwright/test').Page, url: string): Promise<void> {
  await page.goto(url);
  await expect(page.getByTestId('sidebar-collapse-toggle')).toBeVisible({ timeout: 30_000 });
  await expect(page).toHaveURL(url);
}

test('J31a: the notifications screen reads its list from a registered route', async ({ page }) => {
  /*
   * Arm the listener BEFORE navigating. The page issues this request during
   * its first render, so a listener armed after `goto` can miss it and then
   * time out on a request that already succeeded.
   */
  const listRead = page.waitForResponse(
    (response) => new URL(response.url()).pathname.startsWith(LIST_PATH_PREFIX),
    { timeout: 30_000 },
  );

  await gotoSettled(page, BASE_URL + '/app/notifications');

  const response = await listRead;

  /*
   * THE ASSERTION THIS JOURNEY EXISTS FOR.
   *
   * 404 means no route is registered for the path. 401 means the composed
   * AuthConfig refuses the browser session cookie — which is what setting
   * ELITEA_AUTH_CONFIG_FILE on this stack would produce, because the
   * `authEnabled` AuthConfig leaves `SessionSecret` empty. 403 means the
   * project grant is missing. Only 200 proves the whole path.
   */
  expect(
    response.status(),
    `GET ${new URL(response.url()).pathname} must answer 200. ` +
      '404 = the route is unregistered (#413), 401 = the AuthConfig refuses the ' +
      'session cookie, 403 = the project grant is missing.',
  ).toBe(200);

  // A 200 with the wrong body would still be a broken screen. The list
  // contract is `{total, rows}` (internal/api/v2/notifications/api.go).
  const body = (await response.json()) as { total?: unknown; rows?: unknown };
  expect(typeof body.total).toBe('number');
  expect(Array.isArray(body.rows)).toBe(true);

  // The screen itself is alive and reports no failure.
  await expect(searchBox(page)).toBeVisible({ timeout: 20_000 });
  await expect(page.getByRole('alert')).toHaveCount(0);
});

test('J31b: a failing notifications read shows an error, not an empty inbox', async ({ page }) => {
  /*
   * Reproduce the exact response the unregistered route gave: chi's default
   * NotFound handler, which answers `404 page not found` as `text/plain`.
   */
  await page.route(LIST_GLOB, (route) =>
    route.fulfill({ status: 404, contentType: 'text/plain', body: '404 page not found' }),
  );

  await gotoSettled(page, BASE_URL + '/app/notifications');

  // The copy `shared/lib/http-error.ts` builds for a 404.
  await expect(page.getByRole('alert')).toHaveText('The requested resource was not found!', {
    timeout: 20_000,
  });

  // "not an empty inbox" — the branch that hid #413 must not render.
  await expect(page.getByText('No notifications yet', { exact: true })).toHaveCount(0);

  // The failure is scoped to the list body. The rest of the screen still works.
  await expect(searchBox(page)).toBeVisible();
});

test('J31c: the old address /settings/notifications leads to /notifications and keeps the pushed row', async ({
  page,
}) => {
  // The server stores the old address in push payloads and bell links, so it
  // must keep working. The id is a plain GUID; no row has it, so nothing is
  // marked, but the query must survive the redirect.
  const pushed = '00000041-0000-4000-8001-000000000000';
  await page.goto(BASE_URL + `/app/settings/notifications?notification=${pushed}`);
  await expect(page.getByTestId('sidebar-collapse-toggle')).toBeVisible({ timeout: 30_000 });
  await expect(page).toHaveURL(new RegExp(`/app/notifications\\?notification=${pushed}$`));
  await expect(searchBox(page)).toBeVisible({ timeout: 20_000 });
});

test('J31d: equal events are one row with a count, and the row keeps its link and mark button without hover', async ({
  page,
}) => {
  const created = new Date().toISOString();
  const rows = [0, 1, 2, 3].map((index) => ({
    id: `00000051-0000-4000-8001-00000000000${index}`,
    event_type: 'security_signal',
    created_at: created,
    is_seen: false,
    meta: {
      kind: 'signal',
      signal_type: 'platform.chain_broken',
      severity: 'critical',
      category: 'integrity',
      scope: 'central',
      subject: 'platform',
      signal_id: `00000061-0000-4000-8001-00000000000${index}`,
      link: `/security/signals/00000061-0000-4000-8001-00000000000${index}?scope=central`,
      message: 'Critical security signal platform.chain_broken on the platform.',
    },
  }));
  await page.route(LIST_GLOB, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ total: rows.length, rows }) }),
  );

  await gotoSettled(page, BASE_URL + '/app/notifications');

  const row = page.getByTestId('notification-row');
  await expect(row).toHaveCount(1, { timeout: 20_000 });
  await expect(row).toContainText('4 times');
  // No raw type name, no repeated title.
  await expect(row).not.toContainText('platform.chain_broken');
  // Visible without any pointer: the action and the mark button.
  await expect(page.getByTestId('notification-action')).toBeVisible();
  await expect(page.getByTestId('notification-mark-toggle')).toBeVisible();
  // Pointing at the row changes neither.
  await row.hover();
  await expect(page.getByTestId('notification-action')).toBeVisible();
  await expect(page.getByTestId('notification-mark-toggle')).toBeVisible();
});
