/**
 * The Settings menu and its merged pages (owner decision 2026-12-28).
 *
 * What this proves in a real browser: the groups are headings, the merged pages
 * (Webhooks, Action rules, Analytics) keep their tab in the address so a reload
 * and Back land on it, every old address still lands on the right tab with its
 * query, and a narrow window gets the menu as one button. Rights and flags are
 * proven by the unit matrix (`settingsSections.test.ts`, `AnalyticsPage.test.tsx`).
 */
import { expect, test } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.admin });

const SETTINGS = `${BASE_URL}/app/settings`;

test('the menu has its groups as headings and Log out is one click from Profile and preferences', async ({ page }) => {
  await page.goto(`${SETTINGS}/project-general`);
  const nav = page.getByRole('navigation', { name: 'Settings' });
  await expect(nav).toBeVisible({ timeout: 30_000 });
  const headings = await nav.getByRole('heading', { level: 2 }).allTextContents();
  expect(headings.slice(0, 2)).toEqual(['Project', 'Build and connect']);
  expect(headings).toContain('Personal');
  await nav.getByRole('button', { name: 'Profile and preferences' }).click();
  await expect(page).toHaveURL(/\/app\/settings\/preferences/);
  await expect(page.getByRole('button', { name: /^Log out$/ })).toBeVisible();
  await checkA11y(page);
});

// Action rules offers a part only to a person who may read it (unit test `ActionRulesPage.test.tsx`), so its strip
// depends on the persona's rights; Webhooks offers both parts to every member.
for (const [slug, first, second] of [['webhooks', 'Outgoing', 'Incoming']] as const) {
  test(`${slug} keeps its tab in the address: reload and Back land on it`, async ({ page }) => {
    await page.goto(`${SETTINGS}/${slug}`);
    await expect(page.getByRole('tab', { name: first })).toHaveAttribute('aria-selected', 'true', { timeout: 30_000 });
    await page.getByRole('tab', { name: second }).click();
    await expect(page).toHaveURL(new RegExp(`/${slug}\\?tab=`));
    await expect(page.getByRole('tab', { name: second })).toHaveAttribute('aria-selected', 'true');
    await page.reload();
    await expect(page.getByRole('tab', { name: second })).toHaveAttribute('aria-selected', 'true', { timeout: 30_000 });
    await page.goBack();
    await expect(page.getByRole('tab', { name: first })).toHaveAttribute('aria-selected', 'true');
    await checkA11y(page);
  });
}

test('action-rules opens the part its address names and keeps it in the address', async ({ page }) => {
  await page.goto(`${SETTINGS}/action-rules?tab=database`);
  await expect(page.getByTestId('shell-title')).toHaveText('Action rules', { timeout: 30_000 });
  await expect(page).toHaveURL(/\/action-rules\?tab=database/);
});

for (const [old, path, tab] of [
  ['inbound-webhooks', 'webhooks', 'incoming'],
  ['http-actions', 'action-rules', 'http'],
  ['db-actions', 'action-rules', 'database'],
] as const) {
  test(`the old address /settings/${old} lands on ${path} with tab ${tab}`, async ({ page }) => {
    await page.goto(`${SETTINGS}/${old}`, { waitUntil: 'commit' });
    await expect(page).toHaveURL(new RegExp(`/app/settings/${path}\\?tab=${tab}`), { timeout: 30_000 });
  });
}

for (const [old, target, scope] of [
  ['profile', /\/app\/settings\/preferences#account/, undefined],
  ['personalization', /\/app\/settings\/preferences/, undefined],
  ['usage?scope=user', /\/app\/settings\/analytics\?.*tab=spend/, /scope=user/],
] as const) {
  // One page each: WebKit stops a second redirecting navigation that follows the first in the same page.
  test(`the old address /settings/${old} lands on its new page`, async ({ page }) => {
    await page.goto(`${SETTINGS}/${old}`, { waitUntil: 'commit' });
    await expect(page).toHaveURL(target, { timeout: 30_000 });
    if (scope !== undefined) await expect(page).toHaveURL(scope);
  });
}

test('General holds the connection block, and #connection scrolls to it', async ({ page }) => {
  await page.goto(`${SETTINGS}/project-general#connection`);
  await expect(page.locator('#connection')).toBeVisible({ timeout: 30_000 });
  await expect(page.locator('#connection')).toBeInViewport();
});

test('a narrow window gets the menu as one button that unfolds it', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${SETTINGS}/secrets`);
  const toggle = page.getByRole('button', { name: /^Settings: / });
  await expect(toggle).toHaveAttribute('aria-expanded', 'false', { timeout: 30_000 });
  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  await page.getByRole('button', { name: 'Webhooks', exact: true }).click();
  await expect(page).toHaveURL(/\/settings\/webhooks/);
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
});
