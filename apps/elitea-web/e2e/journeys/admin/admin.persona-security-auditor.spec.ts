/**
 * Journey: the security auditor (ADR-0059 R3.13b, issue 2618).
 *
 * The persona holds `security_auditor` alone (`models.admin.audit_trail.view`,
 * `access.roles.view`, `access.breakglass.review` and ADR-0058's reads). It
 * reaches Home, does its main task and is refused one item outside its role:
 *
 *  1. Home shows People and access and Security.
 *  2. It opens the Audit Trail and the access history; each read answers 200
 *     in its own session and the page renders its answer.
 *  3. The review queue: when an elevation waits for its review (the
 *     break-glass journeys end one each, `admin.break-glass*.spec.ts`), it
 *     records an outcome on the review page and the elevation leaves its
 *     queue. When none waits, the queue is empty on the server and the page
 *     shows none.
 *  4. The refusal: a typed `/users` shows the access-denied page, and the
 *     persona's own session reading the user listing answers 403.
 *
 * The review step runs under the named lock the break-glass journeys take
 * (`break-glass-emergency-persona`): they are the only journeys that make an
 * elevation, so while it is held the queue cannot change under this test,
 * and two engines never review the same elevation.
 */
import { test, expect } from '@playwright/test';

import { clickNavItem } from '../../fixtures/adminNavViews';
import { API_BASE } from '../../fixtures/api';
import { acquireNamedLock } from '../../fixtures/mutex';
import { expectForbidden, expectTypedUrlRefused } from '../../fixtures/personaRefusal';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.personas.security_auditor });

const QUEUE_URL = `${API_BASE}/admin/access/elevations?awaiting_review=true&limit=20&offset=0`;

interface ElevationList {
  readonly rows: readonly { readonly id: string }[];
  readonly total: number;
}

test('the security auditor reads the audit trail and the access history, and reviews what waits for it', async ({
  page,
}) => {
  test.setTimeout(180_000);

  /* ── Home ──────────────────────────────────────────────────────────── */
  await page.goto(`${BASE_URL}/admin/app/`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('admin-home')).toBeVisible({ timeout: 30_000 });
  await expect(page.getByTestId('admin-home-view-people_projects')).toBeVisible();
  await expect(page.getByTestId('admin-home-view-security')).toBeVisible();

  /* ── the audit trail ───────────────────────────────────────────────── */
  const traces = page.waitForResponse(
    (r) => r.url().includes('/elitea_core/audit_traces/administration') && r.request().method() === 'GET',
  );
  await page.getByTestId('admin-home-view-link-security').click();
  await clickNavItem(page, 'audit-trail');
  await expect(page).toHaveURL(/\/admin\/app\/audit/);
  expect((await traces).status(), 'the audit trail is the auditor’s to read').toBe(200);
  await expect(page.getByTestId('admin-audit-search')).toBeVisible({ timeout: 20_000 });

  /* ── the access history ────────────────────────────────────────────── */
  await page.goto(`${BASE_URL}/admin/app/security/access-history`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('access-history-table').or(page.getByTestId('access-history-empty'))).toBeVisible({
    timeout: 30_000,
  });
  await expect(page.getByTestId('admin-item-denied')).toHaveCount(0);

  /* ── the review queue ──────────────────────────────────────────────── */
  const release = await acquireNamedLock('break-glass-emergency-persona');
  try {
    const queued = await page.request.get(QUEUE_URL);
    expect(queued.status(), await queued.text()).toBe(200);
    const queue = (await queued.json()) as ElevationList;

    await page.goto(`${BASE_URL}/admin/app/security/break-glass`, { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('break-glass-elevations')).toBeVisible({ timeout: 30_000 });
    const first = queue.rows[0];
    if (first === undefined) {
      expect(queue.total, 'nothing waits for the review').toBe(0);
      await expect(page.getByTestId('break-glass-review-queue')).toHaveCount(0);
      return;
    }

    await page.getByTestId('break-glass-review-queue').getByTestId(`break-glass-review-link-${first.id}`).click();
    const form = page.getByTestId('break-glass-review-form');
    await expect(form).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId('break-glass-review-blocked')).toHaveCount(0);
    await form.getByRole('radio', { name: 'Justified' }).check();
    const replacement = form.getByTestId('break-glass-review-replacement-choice');
    // A sealed sign-in's review also says whether a replacement was issued.
    if ((await replacement.count()) > 0) await replacement.getByRole('radio', { name: 'No' }).check();
    await form.getByTestId('break-glass-review-note').fill('E2E persona journey: the security auditor reviews.');
    const [recorded] = await Promise.all([
      page.waitForResponse(
        (r) => r.url().includes(`/admin/access/elevations/${first.id}/review`) && r.request().method() === 'POST',
      ),
      form.getByTestId('break-glass-review-submit').click(),
    ]);
    expect(recorded.status(), await recorded.text()).toBe(200);

    // From the server: the elevation no longer waits for this reviewer.
    const after = (await (await page.request.get(QUEUE_URL)).json()) as ElevationList;
    expect(after.rows.map((row) => row.id)).not.toContain(first.id);
  } finally {
    await release();
  }
});

test('the security auditor is refused the user directory', async ({ page }) => {
  await expectTypedUrlRefused(page, '/users', 'users', 'Platform administrator');
  await expectForbidden(page.request, 'GET', `${API_BASE}/admin/auth_users/administration?limit=1&offset=0`);
});
