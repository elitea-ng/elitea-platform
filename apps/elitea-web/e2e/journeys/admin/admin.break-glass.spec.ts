/**
 * Journey: break-glass in the console, by two people (ADR-0059 decision 5,
 * "Path 1"; R3.10a, issue 2541; R3.10b, issue 2617).
 *
 *  1. The emergency persona signs in fresh against the OIDC mock and asks
 *     for an elevation on the Break-glass page.
 *  2. The platform-admin persona opens the request at the link of the request
 *     e-mail (`/admin/app/break-glass/requests/<id>`) on a phone, 390 pixels
 *     wide, checks that the page fits, and approves it.
 *  3. The emergency persona starts the elevation. Its sign-in is new, so the
 *     start needs no second sign-in. The banner shows the level and the time
 *     left, and the persona makes a platform change that its standing role
 *     does not allow.
 *  4. The persona ends the elevation with End now in the banner. The banner
 *     goes, and the same change answers 403.
 *
 * No clock is waited for or faked: the fresh sign-in is inside the
 * re-authentication window, and End now ends the elevation, not its expiry.
 * The 401 path of the start, which does need an old sign-in, is the API
 * journey `admin.break-glass-elevation.spec.ts`.
 *
 * Serial across engines through the same named lock as that journey: one
 * person has one open request at a time.
 */
import { test, expect, type APIRequestContext, type Page } from '@playwright/test';

import { ADMIN_PERSONAS } from '../../fixtures/adminPersonas';
import { API_BASE } from '../../fixtures/api';
import { acquireNamedLock } from '../../fixtures/mutex';
import { PHONE_VIEWPORT, expectNoHorizontalScroll } from '../../fixtures/phoneWidth';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

const OIDC_HOST = new RegExp(`oidc\\.localhost:${process.env['E2E_OIDC_PORT'] ?? '9400'}`);
const EMERGENCY = ADMIN_PERSONAS.find((persona) => persona.role === 'emergency_access')!;
const PAGE = `${BASE_URL}/admin/app/security/break-glass`;

/**
 * The platform change: a write of the `analytics` Configuration section with
 * the values it already holds. It needs `runtime.plugins`, which the admin
 * level gives and `emergency_access` does not, and an elevation may make it
 * (`internal/adminaccess/action_rows.go`). Writing the same values back
 * leaves the deployment as it was.
 */
const CHANGE_URL = `${API_BASE}/admin/plugin_config_values/administration/analytics`;

interface OwnRequest {
  request: { id: string; state: string } | null;
}

/** One OIDC round trip against the mock, as the emergency persona. */
async function signIn(page: Page): Promise<void> {
  await page.goto(`${BASE_URL}/auth/oidc/login?target_to=${encodeURIComponent('/admin/app/security/break-glass')}`, {
    waitUntil: 'domcontentloaded',
  });
  await page.waitForURL(OIDC_HOST, { timeout: 15_000 });
  await page.getByLabel('Subject').fill(EMERGENCY.email);
  await page.getByRole('button', { name: 'Authorize', exact: true }).click();
  await page.waitForURL(`${BASE_URL}/**`, { timeout: 15_000 });
}

/**
 * Settles a request a failed run left open, as the approver, so the persona's
 * next request is not refused with `409 elevation_request_pending`.
 */
async function settle(approver: APIRequestContext, request: OwnRequest['request']): Promise<void> {
  if (request?.state === 'requested') {
    await approver.post(`${API_BASE}/admin/access/elevations/${request.id}/deny`, {
      data: { reason_code: 'standing_access_suffices' },
    });
  } else if (request?.state === 'active') {
    await approver.post(`${API_BASE}/admin/access/elevations/${request.id}/end`);
  }
}

/** The platform change in the requester's session; answers the status. */
async function change(page: Page, values: unknown): Promise<number> {
  return (await page.request.put(CHANGE_URL, { data: { values } })).status();
}

test('the Break-glass page fits a phone', async ({ browser }) => {
  const context = await browser.newContext({ storageState: STORAGE_STATE.personas.admin, viewport: PHONE_VIEWPORT });
  try {
    const page = await context.newPage();
    await page.goto(PAGE, { waitUntil: 'domcontentloaded' });
    const form = page.getByTestId('break-glass-request-form');
    await expect(form.or(page.getByTestId('break-glass-own-waiting')).first()).toBeVisible({ timeout: 30_000 });
    await expectNoHorizontalScroll(page, page.getByRole('main'));
  } finally {
    await context.close();
  }
});

test('one person asks, a second approves on a phone, the first starts, changes and ends with End now', async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const release = await acquireNamedLock('break-glass-emergency-persona');
  const requesterContext = await browser.newContext();
  const approverContext = await browser.newContext({
    storageState: STORAGE_STATE.personas.admin,
    viewport: PHONE_VIEWPORT,
  });
  let open: OwnRequest['request'] = null;
  try {
    const requester = await requesterContext.newPage();
    await signIn(requester);

    // A request an earlier failed run left open is settled first.
    const mine = await requester.request.get(`${API_BASE}/admin/access/elevations/mine`);
    expect(mine.status(), await mine.text()).toBe(200);
    await settle(approverContext.request, ((await mine.json()) as OwnRequest).request);

    // Before the elevation the standing role does not allow the change.
    const current = await approverContext.request.get(CHANGE_URL);
    expect(current.status(), await current.text()).toBe(200);
    const values = ((await current.json()) as { values?: unknown }).values ?? {};
    expect(await change(requester, values)).toBe(403);

    // 1. The request, on the Break-glass page.
    await requester.goto(PAGE, { waitUntil: 'domcontentloaded' });
    await requester.getByTestId('break-glass-reason').fill('E2E break-glass console journey');
    await requester.getByTestId('break-glass-ticket').fill('E2E-2617');
    await requester.getByTestId('break-glass-duration').fill('15');
    await requester.getByTestId('break-glass-request-submit').click();
    await expect(requester.getByTestId('break-glass-own-waiting')).toBeVisible({ timeout: 20_000 });
    const asked = (await (await requester.request.get(`${API_BASE}/admin/access/elevations/mine`)).json()) as OwnRequest;
    expect(asked.request?.state).toBe('requested');
    const id = asked.request!.id;
    open = { id, state: 'requested' };

    // 2. The approval, at the link of the request e-mail, on a phone.
    const approver = await approverContext.newPage();
    await approver.goto(`${BASE_URL}/admin/app/break-glass/requests/${id}`, { waitUntil: 'domcontentloaded' });
    const card = approver.getByTestId(`break-glass-request-${id}`);
    await expect(card).toBeVisible({ timeout: 30_000 });
    await expect(card.getByTestId('break-glass-approval-level')).toContainText('Platform administrator');
    await expectNoHorizontalScroll(approver, card);
    await card.getByTestId('break-glass-approve').click();
    const dialog = approver.getByTestId('break-glass-answer-dialog');
    await expect(dialog.getByTestId('break-glass-approve-level')).toContainText('Platform administrator');
    await dialog.getByRole('button', { name: 'Approve' }).click();
    await expect(card.getByTestId('break-glass-request-answered')).toBeVisible({ timeout: 20_000 });
    open = { id, state: 'approved' };

    // 3. The start, in the session that asked, and the change it allows.
    await requester.reload({ waitUntil: 'domcontentloaded' });
    await requester.getByTestId('break-glass-start').click();
    const banner = requester.getByTestId('break-glass-banner');
    await expect(banner).toHaveAttribute('data-state', 'active', { timeout: 20_000 });
    await expect(banner).toContainText('Platform administrator');
    open = { id, state: 'active' };
    expect(await change(requester, values)).toBe(200);

    // 4. End now: the banner goes, and the same change is refused again.
    await banner.getByTestId('break-glass-banner-end').click();
    await expect(banner).toHaveCount(0, { timeout: 20_000 });
    open = null;
    expect(await change(requester, values)).toBe(403);
  } finally {
    await settle(approverContext.request, open).catch(() => undefined);
    await approverContext.close();
    await requesterContext.close();
    await release();
  }
});
