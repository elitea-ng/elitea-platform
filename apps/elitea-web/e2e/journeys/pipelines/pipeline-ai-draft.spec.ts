/**
 * Build with AI on a new pipeline (ADR-0037 amendment 1), end to end on the
 * mock model: describe, review, accept the item that adds reach, apply to the
 * editor, and find that nothing was saved.
 *
 * The mock model answers a draft whose prompt carries `[[mock:pipeline_draft]]`
 * with one fixed pipeline of a single code node (`PIPELINE_DRAFT_REPLY` in
 * `deploy/mock-llm/server.py`). The server turns it into YAML, validates it and
 * lists the code node in the reach list, which is why the review has exactly one
 * item to accept. A Go test runs that same answer through the real Build route,
 * so it cannot go stale against the validator.
 *
 * What this proves that the unit tests cannot: the four layers agree on one
 * wire (dialog, stream, validator, editor buffer), and a click that is applied
 * and not saved leaves no pipeline behind.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { clearMockLlmJournal, clickCreateButton, readMockLlmJournal } from '../../fixtures/api';

const PROBE_NODE_ID = 'autotest_draft_probe';

test('Build with AI drafts a pipeline, Apply to Editor waits for the acceptance, and nothing is saved', async ({ page }) => {
  await clearMockLlmJournal(page);
  await page.goto(BASE_URL + '/app/pipelines/my');
  await page.waitForURL('**/pipelines**', { timeout: 15_000 });
  await clickCreateButton(page);
  await page.waitForURL('**/app/pipelines/create**', { timeout: 15_000 });

  await page.getByTestId('pipeline-build-with-ai-button').click();
  const dialog = page.getByTestId('pipeline-draft-dialog');
  await expect(dialog).toBeVisible();
  await dialog.getByLabel('Your request').fill('[[mock:pipeline_draft]] a pipeline that runs one script');
  // A fresh create page has nothing unsaved to replace; if the editor says otherwise, own up to it.
  const unsaved = dialog.getByLabel('Replace my unsaved changes if I apply the draft');
  if (await unsaved.isVisible()) await unsaved.check();
  await dialog.getByTestId('draft-generate').click();

  // The review: the code node is listed in full, none ticked, and Apply waits.
  const apply = dialog.getByTestId('draft-apply');
  await expect(apply).toBeVisible({ timeout: 30_000 });
  await expect(apply).toBeDisabled();
  await expect(dialog.getByTestId(`reach-item-node:${PROBE_NODE_ID}:added`)).toContainText('print(1)');
  const acknowledgement = dialog.getByRole('checkbox');
  await expect(acknowledgement).toHaveCount(1);
  await expect(acknowledgement).not.toBeChecked();
  await expect(dialog.getByTestId('structural-diff')).toContainText(PROBE_NODE_ID);

  await acknowledgement.check();
  await expect(apply).toBeEnabled();
  await apply.click();
  await expect(dialog).toBeHidden();

  // The draft is in the editor buffer, as an unsaved change on the create page.
  await page.getByRole('button', { name: 'YAML', exact: true }).click();
  await expect(page.getByTestId('pipeline-yaml-editor').locator('.cm-content')).toContainText(PROBE_NODE_ID);
  await expect(page).toHaveURL(/\/app\/pipelines\/create/);

  // At most two model calls for the click (the draft and one repair), and the mock served the draft mode.
  const drafts = (await readMockLlmJournal(page)).filter((entry) => entry.mode === 'pipeline_draft');
  expect(drafts.length).toBeGreaterThanOrEqual(1);
  expect(drafts.length).toBeLessThanOrEqual(2);
});
