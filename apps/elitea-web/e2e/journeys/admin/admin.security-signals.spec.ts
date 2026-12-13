/**
 * Journey: Admin › Security signals (ADR-0058 decision 9).
 *
 * E5.3 (issue 2405): the administrator opens the item from the navigation,
 * the Overview tab opens, and it shows the counts the aggregates route
 * answers in the same session and the posture card. The stack's ledger
 * follows the journeys that ran before, so the counts are compared with the
 * route's own answer, never with a fixed number.
 *
 * E5.4a (issue 2406): the Signals tab opens on the real list route, and a
 * signal opens in the detail drawer. The e2e stack configures no signal key
 * (ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE), so its ledger refuses every
 * signal (`key_missing`) and holds none to open: the drawer case serves the
 * list and detail from the `v2.yaml` examples
 * (`e2e/fixtures/securitySignalListExample.ts`) over the real console.
 *
 * The Rules tab (E5.13c, issue 2675) adds its journey to this file.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { SECURITY_SIGNAL_DETAIL_EXAMPLE, SECURITY_SIGNAL_LIST_EXAMPLE } from '../../fixtures/securitySignalListExample';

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

test('the Signals tab opens on the list route and says what it read', async ({ page }) => {
  const listed = page.waitForResponse(
    (r) => new URL(r.url()).pathname.endsWith('/api/v2/admin/security_signals') && r.request().method() === 'GET',
  );
  await page.goto(`${BASE_URL}/admin/app/security/signals`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('admin-security-signals-tab-signals').click();
  await expect(page).toHaveURL(/\/admin\/app\/security\/signals\/list$/);
  await expect(page.getByTestId('admin-security-signals-tab-signals')).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByTestId('admin-nav-item-security-signals')).toHaveAttribute('aria-current', 'page');

  const read = await listed;
  expect(read.status(), await read.text()).toBe(200);
  const body = (await read.json()) as { readonly signals: readonly unknown[] };
  // The rows the route answered, or its empty state: never the error.
  await expect(
    body.signals.length === 0 ? page.getByTestId('security-signals-empty') : page.getByTestId('security-signals-table'),
  ).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('security-signals-error')).toHaveCount(0);
});

test('a signal opens in the detail drawer', async ({ page }) => {
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/admin/security_signals'),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_LIST_EXAMPLE }),
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/admin/security_signals/${SECURITY_SIGNAL_DETAIL_EXAMPLE.signal_id}`),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_DETAIL_EXAMPLE }),
  );
  const first = SECURITY_SIGNAL_LIST_EXAMPLE.signals[0];
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/admin/security_signals/${first.signal_id}`),
    (route) => route.fulfill({ json: { ...SECURITY_SIGNAL_DETAIL_EXAMPLE, ...first, contributing_signal_ids: [] } }),
  );
  await page.goto(`${BASE_URL}/admin/app/security/signals/list`, { waitUntil: 'domcontentloaded' });
  const row = page.getByTestId(`security-signal-row-${first.signal_id}`);
  await expect(row).toBeVisible({ timeout: 20_000 });
  // The example's actor is affected: under Affected, never under Source.
  await expect(row.getByTestId('security-signal-source')).toHaveText('—');
  await row.click();

  const drawer = page.getByTestId('security-signal-drawer');
  await expect(drawer).toHaveAttribute('data-signal-id', first.signal_id);
  await expect(drawer.getByTestId('security-signal-label-affected')).toBeVisible();
  await expect(drawer.getByTestId('security-signal-audit-link')).toHaveAttribute(
    'href',
    new RegExp(`trace_id=${first.correlation.trace_id}`),
  );
  await expect(page).toHaveURL(new RegExp(`signal=${first.signal_id}`));

  // A notification's address opens the derived signal with its contributing signals.
  await page.goto(`${BASE_URL}/admin/app/security/signals/${SECURITY_SIGNAL_DETAIL_EXAMPLE.signal_id}`, {
    waitUntil: 'domcontentloaded',
  });
  await expect(page.getByTestId('security-signal-contributing')).toBeVisible({ timeout: 20_000 });
});
