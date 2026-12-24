/**
 * Journey: the platform administrator (ADR-0059 R3.13b, issue 2618).
 *
 * The persona holds `admin` alone ("Platform administrator",
 * `e2e/fixtures/adminPersonas.ts`), unlike the harness's admin persona,
 * which also holds a custom role. It reaches Home, changes a Configuration
 * section, and is refused what its role does not give:
 *
 *  1. Home shows the six areas.
 *  2. On Agent rules it changes Credential Review's "Stale After (days)",
 *     saves, and the value comes back from the store after a reload. The
 *     section's value is put back when the test ends. Credential Review is
 *     touched by no other journey, and the change moves only when a
 *     credential counts as stale, which no journey asserts.
 *  3. The refusal. The platform administrator opens every item that has a
 *     page; the only item it lacks is `identity-trust`, which is a half of
 *     the Identity providers page, not a page. So the typed URL is
 *     `/identity-providers`, where the page states that a global
 *     administrator changes the trust settings, and the persona's own
 *     session calling a trust action answers 403 from the server (the gate
 *     refuses before it looks the provider up, so the key need not exist).
 *
 * Both engines change the same section, so the change runs under a named
 * lock and puts the value back before it releases it.
 */
import { test, expect } from '@playwright/test';

import { clickNavItem } from '../../fixtures/adminNavViews';
import { API_BASE } from '../../fixtures/api';
import { acquireNamedLock } from '../../fixtures/mutex';
import { expectForbidden } from '../../fixtures/personaRefusal';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.personas.admin });

const SECTION_URL = `${API_BASE}/admin/plugin_config_values/administration/credential_review`;
const FIELD = 'Stale After (days)';
/** The section's code default (`platformconfig.DefaultStaleAfterDays`). */
const DEFAULT_STALE_AFTER_DAYS = 90;

const VIEWS = ['people_projects', 'models_spend', 'agents', 'security', 'platform'];

test('the platform administrator reaches Home and changes an Agent rules section', async ({ page }) => {
  test.setTimeout(180_000);

  /* ── Home ──────────────────────────────────────────────────────────── */
  await page.goto(`${BASE_URL}/admin/app/`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('admin-home')).toBeVisible({ timeout: 30_000 });
  for (const view of VIEWS) await expect(page.getByTestId(`admin-home-view-${view}`)).toBeVisible();

  /* ── the Configuration section ─────────────────────────────────────── */
  const release = await acquireNamedLock('credential-review-section');
  let restore: number | undefined;
  try {
    const current = await page.request.get(SECTION_URL);
    expect(current.status(), await current.text()).toBe(200);
    const values = ((await current.json()) as { values?: Record<string, unknown> }).values ?? {};
    const stored = values['stale_after_days'];
    restore = typeof stored === 'number' ? stored : DEFAULT_STALE_AFTER_DAYS;
    const changed = restore === DEFAULT_STALE_AFTER_DAYS ? DEFAULT_STALE_AFTER_DAYS + 1 : DEFAULT_STALE_AFTER_DAYS;

    await page.getByTestId('admin-home-view-link-agents').click();
    await clickNavItem(page, 'agent-policies');
    await expect(page).toHaveURL(/\/admin\/app\/agent-policies/);
    // Credential Review is a section of the "content" group of Agent rules
    // (#4201): its field, and the group's one Save, are scoped to them.
    const block = page.getByTestId('admin-agent-policy-credential_review');
    const group = page.getByTestId('admin-agent-policies-group-content');
    const field = block.getByLabel(FIELD);
    await expect(field).toBeVisible({ timeout: 20_000 });
    await field.fill(String(changed));
    const [saved] = await Promise.all([
      page.waitForResponse((r) => r.url().startsWith(SECTION_URL) && r.request().method() === 'PUT'),
      group.getByRole('button', { name: 'Save', exact: true }).click(),
    ]);
    expect(saved.status(), await saved.text()).toBe(200);
    await expect(page.getByTestId('admin-agent-policies-saved-content')).toBeVisible();

    // From the store, not from the form state that wrote it.
    await page.reload({ waitUntil: 'domcontentloaded' });
    await expect(
      page.getByTestId('admin-agent-policy-credential_review').getByLabel(FIELD),
    ).toHaveValue(String(changed), { timeout: 20_000 });
  } finally {
    // Saves are per-key upserts with no delete, so a key that was never
    // stored is written back at its code default: the same value, now
    // stored. CI builds the E2E database fresh for each run.
    if (restore !== undefined) {
      await page.request.put(SECTION_URL, { data: { values: { stale_after_days: restore } } });
    }
    await release();
  }
});

test('the platform administrator is refused the trust half of identity providers', async ({ page }) => {
  await page.goto(`${BASE_URL}/admin/app/identity-providers`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('admin-identity-trust-notice')).toContainText('A global administrator', {
    timeout: 30_000,
  });
  await expect(page.getByTestId('admin-item-denied')).toHaveCount(0);
  await expectForbidden(
    page.request,
    'POST',
    `${API_BASE}/admin/identity_providers/administration/e2e-persona-absent/rebind`,
    {},
  );
});
