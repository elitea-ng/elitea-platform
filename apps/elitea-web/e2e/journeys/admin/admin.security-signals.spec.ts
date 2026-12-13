/**
 * Journey: Admin › Security signals (ADR-0058 decision 9).
 *
 * E5.3 (issue 2405): the administrator opens the item from the navigation,
 * the Overview tab opens, and it shows the counts the aggregates route
 * answers in the same session and the posture card. The stack's ledger
 * follows the journeys that ran before, so the counts are compared with the
 * route's own answer, never with a fixed number.
 *
 * The Signals (E5.4a, issue 2406) and Rules (E5.13c, issue 2675) tabs add
 * their journeys to this file.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.admin });

interface Aggregates {
  readonly series: readonly { readonly count: number }[];
  readonly open_high_severity: number;
}

test('the overview opens for an administrator and shows the counts and the posture card', async ({ page }) => {
  const aggregates = page.waitForResponse(
    (r) => r.url().includes('/api/v2/admin/security_signals/aggregates') && r.request().method() === 'GET',
  );
  const posture = page.waitForResponse(
    (r) => r.url().includes('/api/v2/admin/security_signals/posture') && r.request().method() === 'GET',
  );
  await page.goto(`${BASE_URL}/admin/app/audit`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('admin-nav-item-security-signals').click();
  await expect(page).toHaveURL(/\/admin\/app\/security\/signals$/);
  await expect(page.getByTestId('admin-nav-item-security-signals')).toHaveAttribute('aria-current', 'page');
  await expect(page.getByTestId('admin-security-signals-tab-overview')).toHaveAttribute('aria-selected', 'true');

  const counted = await aggregates;
  expect(counted.status(), await counted.text()).toBe(200);
  const body = (await counted.json()) as Aggregates;
  const total = body.series.reduce((sum, point) => sum + point.count, 0);
  await expect(page.getByTestId('security-count-open-high')).toHaveAttribute(
    'data-count',
    String(body.open_high_severity),
    { timeout: 20_000 },
  );
  await expect(page.getByTestId('security-count-total')).toHaveAttribute('data-count', String(total));
  await expect(page.getByTestId('security-chart')).toBeVisible();
  await expect(page.getByTestId('security-top-projects')).toBeVisible();

  const read = await posture;
  expect(read.status(), await read.text()).toBe(200);
  const card = page.getByTestId('security-posture-card');
  await expect(card).toBeVisible();
  // The stack always reports the modalities it does not inspect (the route
  // states `uninspected_modalities` in every answer).
  await expect(card.locator('[data-reason="uninspected_modalities"]')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('security-posture-error')).toHaveCount(0);
  await expect(page.getByTestId('admin-item-denied')).toHaveCount(0);
});
