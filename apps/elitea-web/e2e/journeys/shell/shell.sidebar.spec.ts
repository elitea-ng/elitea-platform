/**
 * Shell: sidebar nav rail — tooltips, labels, navigation, and Settings in
 * dark mode (onetest package w1-sidebar-menu, EliteaAI/elitea_issues#3846).
 *
 * Ported from ELITEA-1021 (main-area tooltip regression), ELITEA-1023
 * (Applications label), ELITEA-1025 (Settings loads in dark mode) and
 * ELITEA-1026 (sidebar navigation functional after the icon change). See
 * `S/port/ledger-P5-mcp-shell.tsv` for the full per-case disposition,
 * including the cases NOT ported here (the malformed "None" case id, the
 * icon-outline case ELITEA-1024, and the Bare-persona personalization cases,
 * which need a real model turn).
 *
 * Collapsed, the rail is icons only (`SidebarNavItem.tsx`), each wrapped in a
 * `Tooltip` whose title is the row's own label —
 * the same mechanism `chat.navigation.spec.ts` already exercises for the
 * "Agents" row alone. This file asserts the EXACT tooltip text for every
 * main-rail row (ELITEA-1021) and the Applications row specifically in both
 * colour schemes (ELITEA-1023), verified live against this stack before
 * writing this file.
 *
 * REAL LABELS, not the case's literal legacy copy: the toolkits row reads
 * "Toolkits & Indexes" (`navSections.ts`), not "Toolkits" — the same
 * "assert what renders" rule `shell.resources.spec.ts`'s header documents
 * for the Help Center rename.
 */
import { expect, test, type Locator, type Page } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { expectTextSpacingSurvives, expectTypeScale } from '../../fixtures/typeScale';
import { BASE_URL } from '../../../playwright.config';
import { keepThemeOffTheServer } from '../../fixtures/serverTheme';

// The theme is a per-user server preference and this file's tests share a
// persona with parallel workers: keep every page's theme off the server
// (`fixtures/serverTheme.ts`).
test.beforeEach(async ({ page }) => {
  await keepThemeOffTheServer(page);
});

/** `STORAGE_NAMESPACE` + `collapsedPersistence.ts`'s own key (`chat.navigation.spec.ts` uses the same constant). */
const COLLAPSED_KEY = 'el.sidebar.collapsed';

/** Seeds the collapsed flag before the app loads, so there is one path through a test rather than a branch on whatever the last run left. */
async function seedCollapsed(page: Page, collapsed: boolean): Promise<void> {
  await page.addInitScript(
    ([key, value]) => {
      try {
        window.localStorage.setItem(key, value);
      } catch {
        // A browser that refuses storage still renders the default.
      }
    },
    [COLLAPSED_KEY, collapsed ? '1' : '0'] as const,
  );
}

function rail(page: Page) {
  return page.getByRole('navigation', { name: 'side-bar' });
}

/**
 * Hovers `link`, reads the text of the tooltip named `label`, then moves the mouse away so the next hover starts
 * clean. Scoped by name: the previous row's (or the collapse toggle's) tooltip can still be in the DOM while it
 * fades out, and a bare getByRole('tooltip') then resolves to two. Another row's label never shows up as `label`'s.
 */
async function tooltipTextOf(page: Page, link: Locator, label: string): Promise<string> {
  await link.hover();
  const tooltip = page.getByRole('tooltip', { name: label, exact: true });
  await expect(tooltip).toBeVisible({ timeout: 5_000 });
  const text = (await tooltip.innerText()).trim();
  await page.mouse.move(400, 400);
  await expect(tooltip).toBeHidden({ timeout: 5_000 });
  return text;
}

/* ────────────────────────────────────────────────────────────────────────
 * onetest: ELITEA-1021 — the main nav rail's 7 items each show their exact
 * label as a right-side tooltip when the rail is collapsed. Verified live:
 * every one of the 7 renders `getByRole('tooltip')` with the row's own text.
 * ──────────────────────────────────────────────────────────────────────── */
test('SB01: every main-rail icon shows its exact label as a tooltip when collapsed', async ({ page }) => {
  await seedCollapsed(page, false);
  await page.goto(BASE_URL + '/app/chat', { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 20_000 });

  // The a11y sweep runs EXPANDED, before the collapse below; the collapsed
  // rail's New chat icon is covered by `shell.create-button.spec.ts` CR05.
  await checkA11y(page);

  const toggle = page.getByTestId('sidebar-collapse-toggle');
  await toggle.click();
  await expect(toggle).toHaveAccessibleName('Expand sidebar');

  const navRail = rail(page);

  // `navSections()`'s own items this case's steps enumerate — real label
  // for Toolkits ("Toolkits & Indexes"), see the file header. Credentials is
  // in the account menu now (`shell.account-menu.spec.ts`), not on the rail.
  const rows: readonly string[] = ['Chats', 'Agents', 'Pipelines', 'Toolkits & Indexes', 'MCPs', 'Artifacts'];

  for (const label of rows) {
    const link = navRail.getByRole('link', { name: label, exact: true });
    await expect(link, `the ${label} row must exist exactly once`).toHaveCount(1);
    const tooltipText = await tooltipTextOf(page, link, label);
    expect(tooltipText, `${label}'s tooltip must read its own label, not another row's`).toBe(label);
  }

  // Leave the rail as this suite found it.
  await toggle.click();
  await expect(toggle).toHaveAccessibleName('Collapse sidebar');
});

/* ────────────────────────────────────────────────────────────────────────
 * onetest: ELITEA-1023 — "Applications" reads exactly that, expanded label
 * and collapsed tooltip, in both colour schemes. The app's DEFAULT scheme is
 * dark (`shell.theme-brand.spec.ts`), so this test drives dark first and
 * light second, matching the case's own step order.
 * ──────────────────────────────────────────────────────────────────────── */
test('SB02: the Applications row reads "Applications" — expanded label and collapsed tooltip, dark and light', async ({
  page,
}) => {
  await seedCollapsed(page, false);
  await page.goto(BASE_URL + '/app/apps/applications', { waitUntil: 'domcontentloaded' });

  const navRail = rail(page);
  const appsLink = navRail.getByRole('link', { name: 'Applications', exact: true });

  const assertBothModes = async (): Promise<void> => {
    // Expanded: the visible text label.
    await expect(appsLink).toHaveText('Applications', { timeout: 15_000 });

    // Collapsed: the tooltip carries the same exact text.
    const toggle = page.getByTestId('sidebar-collapse-toggle');
    await toggle.click();
    await expect(toggle).toHaveAccessibleName('Expand sidebar');
    const tooltipText = await tooltipTextOf(page, appsLink, 'Applications');
    expect(tooltipText).toBe('Applications');

    // Back to expanded, for the next colour scheme's own assertion.
    await toggle.click();
    await expect(toggle).toHaveAccessibleName('Collapse sidebar');
    await expect(appsLink).toHaveText('Applications', { timeout: 10_000 });
  };

  // ── dark (default) ──────────────────────────────────────────────────────
  await expect(page.locator('html')).toHaveAttribute('data-el-scheme', 'dark');
  await assertBothModes();

  // ── light ────────────────────────────────────────────────────────────────
  await page.goto(BASE_URL + '/app/settings/preferences', { waitUntil: 'domcontentloaded' });
  await page.getByRole('button', { name: 'Light', exact: true }).click();
  await expect(page.locator('html')).toHaveAttribute('data-el-scheme', 'light');
  await page.goto(BASE_URL + '/app/apps/applications', { waitUntil: 'domcontentloaded' });
  await assertBothModes();

  await checkA11y(page);
  // No "switch back to dark" step. `keepThemeOffTheServer` drops the PUT, so
  // the Light click never reached the stored preference, and the scheme lives
  // only in this test's own browser context, which closes with it. The step
  // that used to be here changed nothing anyone else reads, and on webkit it
  // cost the last seven seconds of a 30 s budget: both attempts in CI run
  // 45347805744 timed out inside it, with Dark already pressed.
});

/**
 * Route error boundary copy (same pattern `shell.deeplink.spec.ts` guards
 * against — issue #132's failure mode: a 200 response that still renders
 * "Something went wrong").
 */
const ERROR_BOUNDARY_TEXT = /something went wrong|unexpected error/i;

/* ────────────────────────────────────────────────────────────────────────
 * onetest: ELITEA-1026 — every main-rail item still navigates to its own
 * page, none broken/missing/unresponsive. Broader than `chat.navigation.
 * spec.ts`'s single Agents click: this walks every place row, opening the
 * Workshop group (agents, pipelines, toolkits, MCPs) first.
 *
 * The proof is state-independent on purpose: `Toolkits & Indexes` redirects
 * to its OWN create page when the project holds no toolkit yet
 * (`shouldRedirectToCreatePage`, documented in `mcps.oauth.spec.ts`), so a
 * fixed "list must render" assertion would be true or false depending on
 * what OTHER journeys left in the shared project, not on whether this row's
 * navigation works. Every stop is instead checked the same three ways: the
 * clicked row is now the rail's current page (`aria-current="page"`), the
 * PREVIOUSLY current row is not, and the route did not resolve to the error
 * boundary. The walk ends on the Chats caption, which starts a new chat.
 * ──────────────────────────────────────────────────────────────────────── */
test('SB03: every main-rail item navigates to its own page', async ({ page }) => {
  await seedCollapsed(page, false);
  await page.goto(BASE_URL + '/app/chat', { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 20_000 });

  const navRail = rail(page);
  const workshop = page.getByTestId('shell-elitea-workshop').getByRole('button').first();
  if ((await workshop.getAttribute('aria-expanded')) !== 'true') await workshop.click();
  // Credentials is in the account menu now (`shell.account-menu.spec.ts`).
  const labels: readonly string[] = ['Agents', 'Pipelines', 'Toolkits & Indexes', 'MCPs', 'Artifacts'];

  let previous: Locator | undefined;
  for (const label of labels) {
    const link = navRail.getByRole('link', { name: label, exact: true });
    await link.click();

    await expect(link, `${label} must become the rail's current page`).toHaveAttribute('aria-current', 'page', { timeout: 15_000 });
    if (previous !== undefined) {
      await expect(previous, `the previously current row must not be current any more`).not.toHaveAttribute('aria-current', 'page');
    }
    await expect(page.getByText(ERROR_BOUNDARY_TEXT)).toHaveCount(0);
    // Typography spec rev. 2 §4.6: every page the rail reaches paints its
    // text on the one 12/14/16/20 ladder.
    await expectTypeScale(page, label);

    previous = link;
  }
  // …and the shell's controls survive the WCAG 1.4.12 text-spacing overrides.
  await expectTextSpacingSurvives(page, 'app shell');

  // Closing the loop: the case's own steps start from Chat; the Chats caption
  // returns there with a new chat, the composer back too.
  await page.getByTestId('shell-chats-caption').click();
  await expect(page).toHaveURL(/\/app\/chat(\?|$)/, { timeout: 15_000 });
  await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 15_000 });

  await checkA11y(page);
});

/* ────────────────────────────────────────────────────────────────────────
 * onetest: ELITEA-1025 — the Settings panel loads fully in dark mode across
 * every sub-section. REAL section labels (`settingsSections.ts`): "AI
 * Providers" not "AI Configuration", and there is no "Monitoring" section at
 * all in this app (only "Analytics"/"Usage", both platform-flag gated) — the
 * case's own "Monitoring" step is therefore not asserted; every OTHER
 * sub-section the case names (Personal Tokens, Secrets, Users) is, plus "AI
 * Providers" standing in for "AI Configuration".
 * ──────────────────────────────────────────────────────────────────────── */
test('SB04: the Settings drawer loads every sub-section fully in dark mode', async ({ page }) => {
  await page.goto(BASE_URL + '/app/settings/preferences', { waitUntil: 'domcontentloaded' });
  await page.getByRole('button', { name: 'Dark', exact: true }).click();
  await expect(page.locator('html')).toHaveAttribute('data-el-scheme', 'dark');

  await page.goto(BASE_URL + '/app/settings/model-configuration', { waitUntil: 'domcontentloaded' });

  // AI Providers (this test's own landing tab): a real, data-bearing control.
  await expect(page.getByText('Request a model connection', { exact: true })).toBeVisible({ timeout: 15_000 });

  // Personal Tokens.
  await page.getByRole('button', { name: 'Personal tokens', exact: true }).click();
  await expect(page.getByText('TOKEN NAME', { exact: false })).toBeVisible({ timeout: 15_000 });

  // Secrets.
  await page.getByRole('button', { name: 'Secrets', exact: true }).click();
  await expect(page.getByRole('grid')).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText('Rows per page', { exact: true })).toBeVisible();

  // Users (project 1 is not this persona's personal project, so the tab is offered — `settingsSections.ts`'s `isPersonalProject` gate).
  await page.getByRole('button', { name: 'Members', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Invite', exact: true })).toBeVisible({ timeout: 15_000 });

  await checkA11y(page);

  await page.getByRole('button', { name: 'Profile and preferences', exact: true }).click();
  await page.getByRole('button', { name: 'Light', exact: true }).click();
  await expect(page.locator('html')).toHaveAttribute('data-el-scheme', 'light');
  await page.getByRole('button', { name: 'Dark', exact: true }).click();
  await expect(page.locator('html')).toHaveAttribute('data-el-scheme', 'dark');
});
