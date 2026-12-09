/**
 * Onetest wave-1 tail (T1b, folder `agents`) — ELITEA-0105, the Run History
 * panel's own CONTENT (title, close). `agents.run-history.spec.ts` proves
 * what the tab lists; this file covers the panel's title text and its close
 * control.
 *
 * The agent History is the editor Test scope since issue 3402 (owner
 * decision 2026-12-09), so it no longer lists the ordinary conversation this
 * file used to seed. The case that read a version name off such a row went
 * with it: a Test context names its saved version ("Saved version …"), which
 * `EditApplicationEditorTabs.test.tsx` covers against the Test listing.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { AUTOTEST_PREFIX, createAgent, deleteAgent } from '../../fixtures/api';

function uniqueName(tag: string): string {
  return `${AUTOTEST_PREFIX}${tag}-${Date.now()}`;
}

/* onetest: ELITEA-0105 (real half) — the Run History panel opens titled "Run history", and its close (X) control closes it back to the plain editor. */
test('the Run History panel is titled "Run history" and its close control closes it', async ({ page, request }) => {
  const agentName = uniqueName('runhist-title-agent');
  const agent = await createAgent(page.request, agentName);

  try {
    await page.goto(`${BASE_URL}/app/agents/all/${agent.id}`);
    await expect(page.getByTestId('edit-application-editor-tabs')).toBeVisible({ timeout: 20_000 });
    await page.getByTestId('edit-application-tab-history').click();

    const panel = page.getByTestId('run-history-panel');
    await expect(panel).toBeVisible({ timeout: 20_000 });
    await expect(panel.getByText('Run history', { exact: true })).toBeVisible();

    await panel.getByTestId('run-history-close').click();
    await expect(panel).toHaveCount(0);
    await expect(page.getByTestId('edit-application-configuration-tab-panel')).toBeVisible();
  } finally {
    await deleteAgent(request, agent.id);
  }
});
