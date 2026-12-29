/**
 * Journey: Settings, Backup and restore (issue 3920)
 *
 * A project administrator backs up the project and looks at the result, against
 * the real server:
 *
 *  - the dialog offers definitions (always) and agent memory (on), and says in
 *    words that a lost passphrase cannot be recovered;
 *  - the backup runs on the server and its row turns Ready; the page asks again
 *    by itself while it runs;
 *  - Details names what the file holds; Download hands the browser the file;
 *  - the restore dialog reads the kept backup and shows the preview, which writes
 *    nothing. The journey stops there on purpose: a restore adds objects to a
 *    project of the shared stack, and starting one is covered by the component
 *    tests and by the server's tests on a real database;
 *  - the backup is deleted at the end, also when a step fails.
 *
 * What a category cannot be chosen for depends on the server's build and on the
 * platform settings, so the journey asserts the always-on categories and not the
 * closed ones.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { API_BASE, DEFAULT_PROJECT_ID } from '../../fixtures/api';
import { checkA11y } from '../../fixtures/axe';

test.use({ storageState: STORAGE_STATE.admin });

const PAGE = `${BASE_URL}/app/settings/backup`;
const BACKUPS = `${API_BASE}/projects/${DEFAULT_PROJECT_ID}/backups`;

test('Settings/backup makes a backup, shows what it holds, downloads it and previews a restore', async ({ page }) => {
  test.setTimeout(180_000);
  const request = page.request;
  const idsOf = async (): Promise<string[]> => {
    const listed = await request.get(BACKUPS);
    if (!listed.ok()) return [];
    return ((await listed.json()) as { items?: { id: string }[] }).items?.map((backup) => backup.id) ?? [];
  };
  const before = new Set(await idsOf());
  try {
    await page.goto(PAGE);
    await expect(page.getByRole('heading', { name: 'Backup and restore' }).first()).toBeVisible({ timeout: 20_000 });
    await checkA11y(page);

    await page.getByTestId('backup-create-button').click();
    const dialog = page.getByTestId('backup-create-dialog');
    await expect(dialog).toBeVisible();
    const definitions = dialog.getByRole('checkbox', { name: 'Definitions and skill files' });
    await expect(definitions).toBeChecked();
    await expect(definitions).toBeDisabled();
    await expect(dialog.getByRole('checkbox', { name: 'Agent memory' })).toBeChecked();
    await expect(dialog.getByTestId('backup-passphrase-warning')).toContainText('cannot be recovered');
    await checkA11y(page);
    await dialog.getByRole('button', { name: 'Start backup' }).click();
    await expect(dialog).toBeHidden({ timeout: 20_000 });

    // The row of the backup this run made, not any ready row of the shared project.
    await expect.poll(async () => (await idsOf()).filter((id) => !before.has(id)).length, { timeout: 20_000 }).toBe(1);
    const madeId = (await idsOf()).find((id) => !before.has(id));
    const ready = page.locator(`[data-testid="backup-row-${String(madeId)}"][data-state="ready"]`);
    await expect(ready).toBeVisible({ timeout: 120_000 });
    await checkA11y(page);

    await ready.getByTestId('backup-action-details').click();
    const details = page.getByTestId('backup-details-dialog');
    await expect(details.getByTestId('backup-details-categories')).toContainText('Definitions and skill files');
    await details.getByRole('button', { name: 'Close' }).click();

    const download = page.waitForEvent('download');
    await ready.getByTestId('backup-action-download').click();
    expect((await download).suggestedFilename()).toMatch(/\.elitea-backup$/);

    await ready.getByTestId('backup-action-restore').click();
    const restore = page.getByTestId('restore-dialog');
    await expect(restore.getByTestId('restore-source-name')).toBeVisible();
    await restore.getByTestId('restore-preview-button').click();
    await expect(restore.getByTestId('restore-preview')).toBeVisible({ timeout: 60_000 });
    await expect(restore.getByTestId('restore-objects')).toBeVisible();
    await expect(restore.getByTestId('restore-start')).toBeEnabled();
    await checkA11y(page);
    await restore.getByRole('button', { name: 'Close' }).click();

    await ready.getByTestId('backup-action-delete').click();
    await page.getByRole('dialog').getByRole('button', { name: 'Delete backup' }).click();
    await expect(ready).toBeHidden({ timeout: 20_000 });
  } finally {
    // A backup left behind would count against the ten the server keeps. Only the ones this journey made are deleted;
    // one that still runs answers 409 and the server drops it with its seven days.
    for (const id of await idsOf()) {
      if (!before.has(id)) await request.delete(`${BACKUPS}/${id}`);
    }
  }
});
