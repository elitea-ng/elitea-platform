/**
 * The admin menu shows one work view at a time: a switcher with the views a
 * person can open, and the pages of the current view. These helpers read and
 * walk that menu for the journeys, so none of them has to know which view a
 * page is in.
 *
 * `WORK_VIEW_PAGES` repeats the table of `src/pages/admin/adminWorkViews.ts`;
 * `adminWorkViews.test.ts` fails when the two differ.
 */
import { expect, type Page } from '@playwright/test';

export const WORK_VIEW_PAGES: Readonly<Record<string, readonly string[]>> = {
  people_projects: ['users', 'projects', 'app-requests', 'access', 'identity-providers', 'scim'],
  models_spend: [
    'providers-models',
    'models-pricing',
    'tool-prices',
    'usage',
    'logs',
    'llm-governance',
    'budgets-alerts',
  ],
  agents: [
    'agent-registry',
    'connector-requests',
    'delegation-review',
    'toolkits',
    'credential-inventory',
    'kill-switch',
    'agent-policies',
  ],
  security: ['security-signals', 'audit-trail', 'break-glass', 'data-retention'],
  platform: ['configuration', 'branding', 'email', 'ai-instructions', 'schedules-tasks', 'service-descriptors', 'secrets', 'client-applications'],
};

/** The view a page is in. */
export function viewOfPage(pageId: string): string {
  const found = Object.entries(WORK_VIEW_PAGES).find(([, pages]) => pages.includes(pageId));
  if (found === undefined) throw new Error(`no work view holds the page ${pageId}`);
  return found[0];
}

/** The views a person sees for the pages their roles open, each with those pages in menu order. */
export function expectedViews(openPages: readonly string[]): Record<string, string[]> {
  const result: Record<string, string[]> = {};
  for (const [view, pages] of Object.entries(WORK_VIEW_PAGES)) {
    const held = pages.filter((id) => openPages.includes(id));
    if (held.length > 0) result[view] = held;
  }
  return result;
}

/** Opens the page in the menu: its view first, when the menu shows another one. */
export async function clickNavItem(page: Page, pageId: string): Promise<void> {
  const item = page.getByTestId(`admin-nav-item-${pageId}`);
  if ((await item.count()) === 0) {
    await page.getByTestId(`admin-nav-view-${viewOfPage(pageId)}`).click();
    await expect(page.getByTestId(`admin-nav-view-pages-${viewOfPage(pageId)}`)).toBeVisible({ timeout: 20_000 });
  }
  await item.click();
}

async function pagesShown(page: Page, viewId: string): Promise<string[]> {
  const section = page.getByTestId(`admin-nav-view-pages-${viewId}`);
  await expect(section).toBeVisible({ timeout: 20_000 });
  return section
    .locator('a[data-testid^="admin-nav-item-"]')
    .evaluateAll((anchors) =>
      anchors.map((anchor) => (anchor.getAttribute('data-testid') ?? '').replace('admin-nav-item-', '')),
    );
}

/**
 * The views and pages the menu offers, read by opening each view. With one
 * view there is no switcher and the pages shown are that view's.
 */
export async function walkNavViews(page: Page): Promise<Record<string, string[]>> {
  const nav = page.getByTestId('admin-nav');
  await expect(nav).toBeVisible({ timeout: 30_000 });
  const switcher = page.getByTestId('admin-nav-views');
  const found: Record<string, string[]> = {};
  if ((await switcher.count()) === 0) {
    const section = nav.locator('section[data-testid^="admin-nav-view-pages-"]');
    await expect(section).toHaveCount(1, { timeout: 20_000 });
    const viewId = ((await section.getAttribute('data-testid')) ?? '').replace('admin-nav-view-pages-', '');
    found[viewId] = await pagesShown(page, viewId);
    return found;
  }
  const ids = await switcher
    .locator('a[data-testid^="admin-nav-view-"]')
    .evaluateAll((anchors) =>
      anchors.map((anchor) => (anchor.getAttribute('data-testid') ?? '').replace('admin-nav-view-', '')),
    );
  for (const viewId of ids) {
    await page.getByTestId(`admin-nav-view-${viewId}`).click();
    found[viewId] = await pagesShown(page, viewId);
  }
  return found;
}
