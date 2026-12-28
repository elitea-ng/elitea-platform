/**
 * Journey: the `emergency_access` persona (ADR-0059 R3.13b, issue 2618).
 *
 * The persona holds `emergency_access` alone (`access.breakglass.request`).
 * It reaches Home, files an elevation request, and is refused one item
 * outside its role:
 *
 *  1. Home is the request form with the sealed sign-in runbook (decision 6,
 *     R3.3b): its only item is Break-glass.
 *  2. It files a request on that form; Home then shows the request waiting,
 *     and the server holds it as `requested`.
 *  3. The refusal: a typed `/users` shows the access-denied page, and the
 *     persona's own session reading the elevation history (which needs
 *     `access.roles.view`) answers 403.
 *
 * The request is denied again by the platform-admin persona when the test
 * ends, so nothing it filed is left to start. One person has one open
 * request at a time, so the journey takes the named lock of the other
 * journeys that drive this persona (`admin.break-glass*.spec.ts`), and
 * settles a request a failed run left open before it asks.
 */
import { test, expect, request as playwrightRequest, type APIRequestContext } from '@playwright/test';

import { API_BASE } from '../../fixtures/api';
import { acquireNamedLock } from '../../fixtures/mutex';
import { expectForbidden, expectTypedUrlRefused } from '../../fixtures/personaRefusal';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.personas.emergency_access });

interface OwnRequest {
  readonly request: { readonly id: string; readonly state: string } | null;
}

/** Denies a waiting request and ends an active one, as the approver. */
async function settle(approver: APIRequestContext, request: OwnRequest['request']): Promise<void> {
  if (request?.state === 'requested') {
    await approver.post(`${API_BASE}/console/access/elevations/${request.id}/deny`, {
      data: { reason_code: 'standing_access_suffices' },
    });
  } else if (request?.state === 'active') {
    await approver.post(`${API_BASE}/console/access/elevations/${request.id}/end`);
  }
}

test('the emergency persona lands on the request form and files an elevation request', async ({ page }) => {
  test.setTimeout(180_000);
  const release = await acquireNamedLock('break-glass-emergency-persona');
  const approver = await playwrightRequest.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE.personas.admin });
  let open: OwnRequest['request'] = null;
  try {
    const mineUrl = `${API_BASE}/console/access/elevations/mine`;
    const before = await page.request.get(mineUrl);
    expect(before.status(), await before.text()).toBe(200);
    await settle(approver, ((await before.json()) as OwnRequest).request);

    /* ── Home ────────────────────────────────────────────────────────── */
    await page.goto(`${BASE_URL}/console/`, { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('admin-home-emergency')).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId('admin-home-runbook')).toBeVisible();
    const form = page.getByTestId('break-glass-request-form');
    await expect(form).toBeVisible({ timeout: 20_000 });

    /* ── the request ─────────────────────────────────────────────────── */
    await page.getByTestId('break-glass-reason').fill('E2E persona journey: the emergency persona asks.');
    await page.getByTestId('break-glass-ticket').fill('E2E-2618');
    await page.getByTestId('break-glass-duration').fill('15');
    const [asked] = await Promise.all([
      page.waitForResponse((r) => r.url().endsWith('/console/access/elevations') && r.request().method() === 'POST'),
      page.getByTestId('break-glass-request-submit').click(),
    ]);
    expect(asked.status(), await asked.text()).toBe(201);
    // Recorded at once, so the finally settles it whatever fails next.
    open = { id: ((await asked.json()) as { id: string }).id, state: 'requested' };
    // Home now shows the request waiting, in place of the form.
    await expect(page.getByTestId('admin-home-emergency').getByTestId('break-glass-own-waiting')).toBeVisible({
      timeout: 20_000,
    });
    const mine = (await (await page.request.get(mineUrl)).json()) as OwnRequest;
    expect(mine.request?.state).toBe('requested');
    expect(mine.request?.id).toBe(open.id);

    /* ── the refusal ─────────────────────────────────────────────────── */
    await expectTypedUrlRefused(page, '/users', 'users', 'Platform administrator');
    await expectForbidden(page.request, 'GET', `${API_BASE}/console/access/elevations?limit=1`);
  } finally {
    await settle(approver, open).catch(() => undefined);
    await approver.dispose();
    await release();
  }
});
