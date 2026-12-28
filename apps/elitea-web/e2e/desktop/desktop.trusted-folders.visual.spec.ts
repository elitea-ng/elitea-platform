/**
 * `@visual` shots of Settings › Trusted folders (#3062) on the desktop shell's dev harness, the page that renders only in
 * the desktop build (#3075). The `desktop-visual` project of `playwright.desktop.config.ts` runs it inside the pinned
 * Playwright container in ci-web-e2e.yml's `visual` job; the journey beside it (`desktop.trusted-folders.spec.ts`) is
 * the behaviour, these are the look.
 *
 * - trusted-folders-states: one folder trusted and one paused by the policy.
 * - trusted-folders-empty: no folder trusted yet (`&trustEmpty`).
 */
import { expect, test } from '@playwright/test';

import { SNAPSHOT_TOLERANCE } from '../visual/lib/settle';

// A cold Vite server compiles the whole shell on the first load.
test.setTimeout(180_000);

test('@visual trusted-folders-states', async ({ page }) => {
  await page.goto('/?harness&at=/settings/trusted-folders');
  await expect(page.getByRole('heading', { name: 'Trusted folders' })).toBeVisible({ timeout: 150_000 });
  await expect(page.getByTestId('trusted-folder-w1')).toContainText('elitea-platform');
  await expect(page.getByTestId('trusted-folder-w2')).toContainText('docs');
  await expect(page).toHaveScreenshot('trusted-folders-states.png', { ...SNAPSHOT_TOLERANCE });
});

test('@visual trusted-folders-empty', async ({ page }) => {
  await page.goto('/?harness&trustEmpty&at=/settings/trusted-folders');
  await expect(page.getByRole('heading', { name: 'Trusted folders' })).toBeVisible({ timeout: 150_000 });
  await expect(page.getByTestId('trusted-folders-empty')).toBeVisible();
  await expect(page).toHaveScreenshot('trusted-folders-empty.png', { ...SNAPSHOT_TOLERANCE });
});
