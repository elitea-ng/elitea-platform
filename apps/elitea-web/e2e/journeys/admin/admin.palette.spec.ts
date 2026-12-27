/**
 * Journey: Console › the command palette (Cmd/Ctrl+K), issue 4202.
 *
 * ## What it proves
 *
 *  - The chord opens the palette from a text field and gives the focus back to
 *    that field on Escape. A unit test cannot say what the BROWSER does with
 *    Ctrl+K (it focuses the omnibox unless the page stops it), so this runs it.
 *  - A page name finds the page and Enter OPENS it: the click-through is the
 *    claim, a listing of rows is not.
 *  - An entity is searched by the server and opens its page already searched:
 *    the users list shows the name in its own search box.
 *  - A security auditor is offered no Users, Models or Configuration entry and
 *    its browser sends no request to those APIs while it types.
 *
 * The identities are the stack's seeded synthetic ones (`E2E Admin`).
 */
import { test, expect, type Page } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

/** The chord every platform: Cmd on macOS, Ctrl elsewhere. */
const CHORD = 'ControlOrMeta+k';

async function openUsers(page: Page): Promise<void> {
  await page.goto(`${BASE_URL}/console/users`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('admin-users-search')).toBeVisible({ timeout: 30_000 });
}

test.describe('Console › command palette (administrator)', () => {
  test.use({ storageState: STORAGE_STATE.admin });

  test('Cmd/Ctrl+K opens from a text field, is accessible, and Escape returns the focus', async ({ page }) => {
    await openUsers(page);
    const field = page.getByTestId('admin-users-search');
    await field.focus();
    await page.keyboard.press(CHORD);

    const dialog = page.getByRole('dialog', { name: 'Search the console' });
    await expect(dialog).toBeVisible();
    const input = dialog.getByTestId('admin-palette-input');
    await expect(input).toBeFocused();
    // The browser did not take the chord: the page is still the console.
    await expect(page).toHaveURL(/\/console\/app\/users/);

    await input.fill('audit');
    await expect(dialog.getByTestId('admin-palette-results')).toBeVisible();
    await checkA11y(page);

    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    await expect(field).toBeFocused();
  });

  test('a page name finds the page, and Enter opens it', async ({ page }) => {
    await openUsers(page);
    await page.getByTestId('admin-nav-search').click();
    const dialog = page.getByRole('dialog', { name: 'Search the console' });
    await dialog.getByTestId('admin-palette-input').fill('audit');

    await expect(dialog.getByRole('option', { name: /^Audit/ }).first()).toBeVisible();
    await expect(dialog.getByRole('option', { name: /Access history/ })).toBeVisible();
    await page.keyboard.press('Enter');

    await expect(page).toHaveURL(/\/console\/app\/audit/);
    await expect(dialog).toBeHidden();
  });

  test('a plain word finds the page it belongs to', async ({ page }) => {
    await openUsers(page);
    await page.getByTestId('admin-nav-search').click();
    const dialog = page.getByRole('dialog', { name: 'Search the console' });
    await dialog.getByTestId('admin-palette-input').fill('stop agents');

    await expect(dialog.getByRole('option', { name: /^Kill switch/ })).toBeVisible();
  });

  test('a user is searched by the server and opens the users list already searched', async ({ page }) => {
    await openUsers(page);
    const dialog = page.getByRole('dialog', { name: 'Search the console' });
    // The page can be painted a moment before the console listens for the key.
    await expect(async () => {
      if (!(await dialog.isVisible())) await page.keyboard.press('/');
      await expect(dialog).toBeVisible({ timeout: 1_000 });
    }).toPass({ timeout: 15_000 });
    await dialog.getByTestId('admin-palette-input').fill('E2E Admin');

    const users = dialog.getByTestId('admin-palette-group-users');
    await expect(users.getByRole('option', { name: /E2E Admin/ }).first()).toBeVisible({ timeout: 15_000 });
    await users.getByRole('option', { name: /E2E Admin/ }).first().click();

    await expect(page).toHaveURL(/\/console\/app\/users\?q=E2E(\+|%20)Admin/);
    await expect(page.getByTestId('admin-users-search')).toHaveValue('E2E Admin');
  });
});

test.describe('Console › command palette (security auditor)', () => {
  test.use({ storageState: STORAGE_STATE.personas.security_auditor });

  test('is offered no Users, Models or Configuration entry and asks none of their APIs', async ({ page }) => {
    const asked: string[] = [];
    page.on('request', (request) => {
      const url = request.url();
      // The auditor opens Access, which carries a Settings tab, so the section list is asked once for it (#4788).
      if (/\/console\/(auth_users|gateway\/models)\b/.test(url)) asked.push(url);
    });
    await page.goto(`${BASE_URL}/console/audit`, { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('admin-nav')).toBeVisible({ timeout: 30_000 });
    await page.keyboard.press(CHORD);

    const dialog = page.getByRole('dialog', { name: 'Search the console' });
    const input = dialog.getByTestId('admin-palette-input');
    await input.fill('users');
    await expect(dialog.getByText('No results for “users”.')).toBeVisible();
    await input.fill('configuration');
    await expect(dialog.getByText('No results for “configuration”.')).toBeVisible();
    await input.fill('audit');
    await expect(dialog.getByRole('option', { name: /^Audit/ }).first()).toBeVisible();

    // Past the 250 ms debounce with two characters typed.
    await page.waitForTimeout(600);
    expect(asked).toEqual([]);
  });
});
