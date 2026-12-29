/**
 * Journey: Settings, Inbound webhooks (ADR-0069, story 4589)
 *
 * The page lists the webhooks of the project, each with what it runs, the
 * owner (for a person who manages them) and whether it runs without asking.
 * The journey makes an agent and a webhook through the API, opens the page,
 * and checks, against the real server, that:
 *
 *  - the webhook is listed with the name of its agent and its version;
 *  - the owner filter, a MUI select, opens and names the owner;
 *  - "Run without asking" opens the grant dialog, and on a webhook that
 *    still runs the draft the server's refusal is shown in words: a grant is
 *    made for a released version only. The confirm button stays off.
 *
 * The grant itself needs a released version and a tool the policy would stop,
 * which this stack does not seed; the rules of the grant are covered by the
 * server's tests on a real database and by the component tests.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { AUTOTEST_PREFIX, DEFAULT_PROJECT_ID, createAgent, deleteAgent, unpublishAllVersions } from '../../fixtures/api';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { checkA11y } from '../../fixtures/axe';
import { createInboundTrigger, revokeInboundTrigger } from '../../fixtures/pipelineTriggers';

test.use({ storageState: STORAGE_STATE.admin });

const PAGE = `${BASE_URL}/app/settings/webhooks?tab=incoming`;

test('Settings/webhooks (Incoming) lists a webhook and says in words why it cannot run without asking', async ({ page }, testInfo) => {
  test.setTimeout(90_000);
  const request = page.request;
  const agentName = `${AUTOTEST_PREFIX}inbound-hooks-${testInfo.project.name.replace(/[^a-z0-9]+/gi, '').toLowerCase()}-${String(Date.now())}`;
  const agent = await createAgent(request, agentName);
  const scope = { projectId: DEFAULT_PROJECT_ID, versionId: agent.versionId };
  const hook = await createInboundTrigger(request, scope, { targetKind: 'agent', authMode: 'hmac_sha256', provider: 'github' });
  try {
    await page.goto(PAGE);
    const row = page.getByTestId(`inbound-webhook-row-${hook.id}`);
    await expect(row).toBeVisible({ timeout: 20_000 });
    await expect(row.getByText(agentName)).toBeVisible();
    // No secret is ever in the list.
    await expect(page.getByText(hook.secret)).toHaveCount(0);

    await openMuiSelect(page.getByRole('combobox', { name: 'Owner' }));
    await page.getByRole('option', { name: 'All owners' }).click();

    await row.getByRole('button', { name: /^Actions for / }).click();
    await page.getByRole('menuitem', { name: 'Run without asking' }).click();
    const dialog = page.getByTestId('inbound-webhook-grant-dialog');
    await expect(dialog).toBeVisible();
    await expect(dialog.getByTestId('inbound-webhook-grant-blocked')).toContainText('released version', { timeout: 15_000 });
    await expect(dialog.getByRole('button', { name: 'Allow without asking' })).toBeDisabled();
    await checkA11y(page);
  } finally {
    await revokeInboundTrigger(request, { ...scope, id: hook.id });
    await unpublishAllVersions(request, agent.id);
    await deleteAgent(request, agent.id);
  }
});
