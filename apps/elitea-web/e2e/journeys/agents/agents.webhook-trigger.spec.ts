/**
 * THE AGENT'S INBOUND WEBHOOK, FROM THE EDITOR TO A REAL SENDER (legacy issue
 * 6656, moved to the webhook routes by #4589).
 *
 * The agent editor has a Webhooks section. This file drives both halves: the
 * section makes the webhook in the browser, and the ANONYMOUS sender of
 * `e2e/fixtures/pipelineTriggers.ts` calls the address the way a webhook
 * sender does, with no session cookie, because the inbound route is mounted
 * above the Auth group.
 *
 * The journeys stack composes no worker, so an ACCEPTED credential answers 503
 * with the runtime's own sentence, and a refused one answers 401 with the
 * shared refusal. `expectCredentialAccepted` admits the 202 a stack with a
 * runtime answers too. See `pipelines.webhook-trigger.spec.ts` for the reasoning.
 */
import { createHmac } from 'node:crypto';

import { expect, test, type Page } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { AUTOTEST_PREFIX, DEFAULT_PROJECT_ID, createAgent, deleteAgent, type CreatedAgent } from '../../fixtures/api';
import { openMuiSelect } from '../../fixtures/muiSelect';
import {
  GITHUB_SIGNATURE_HEADER,
  expectCredentialAccepted,
  expectCredentialRefused,
  listInboundTriggers,
  readInboundTrigger,
  revokeAllInboundTriggers,
  sendWebhook,
  webhookSender,
} from '../../fixtures/pipelineTriggers';

const created: CreatedAgent[] = [];

test.afterEach(async ({ page }) => {
  while (created.length > 0) {
    const agent = created.pop();
    if (agent === undefined) continue;
    await revokeAllInboundTriggers(page.request, { projectId: DEFAULT_PROJECT_ID, versionId: agent.versionId });
    await deleteAgent(page.request, agent.id);
  }
});

async function agentWithEditorOpen(page: Page, label: string): Promise<CreatedAgent> {
  const name = `${AUTOTEST_PREFIX}agent-wh-${label}-${String(Date.now() % 1e9)}-${String(Math.floor(Math.random() * 1e4))}`;
  const agent = await createAgent(page.request, name);
  created.push(agent);
  await page.goto(`${BASE_URL}/app/agents/all/${agent.id}`);
  await expect(page.getByTestId('edit-application-configuration-tab-panel')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('edit-application-triggers-panel')).toBeVisible();
  return agent;
}

/** Open the create dialog, name the webhook, choose the sender, and create it. */
async function createFromEditor(page: Page, name: string, sender?: string): Promise<{ address: string; secret: string }> {
  await page.getByTestId('inbound-webhook-create').click();
  await page.getByTestId('inbound-webhook-name').fill(name);
  if (sender !== undefined) {
    await openMuiSelect(page.getByRole('combobox', { name: 'Sender' }));
    await page.getByRole('option', { name: sender }).click();
  }
  await page.getByTestId('inbound-webhook-create-dialog').getByRole('button', { name: 'Create webhook' }).click();
  // The secret is shown once, after the create.
  await expect(page.getByTestId('inbound-webhook-secret-once')).toBeVisible({ timeout: 15_000 });
  const secret = (await page.getByTestId('inbound-webhook-secret-value').textContent())?.trim() ?? '';
  const address = (await page.getByTestId('inbound-webhook-secret-address').textContent())?.trim() ?? '';
  await page.getByTestId('inbound-webhook-secret-done').click();
  return { address, secret };
}

test('the agent editor makes a webhook a sender can call, and revoking it stops the sender', async ({ page }) => {
  test.setTimeout(90_000);
  const agent = await agentWithEditorOpen(page, 'bearer');
  const scope = { projectId: DEFAULT_PROJECT_ID, versionId: agent.versionId };

  // A new agent has no webhook, and says so rather than showing an empty address.
  await expect(page.getByText('You have no webhooks on this version yet.')).toBeVisible();
  const made = await createFromEditor(page, `${AUTOTEST_PREFIX}agent-hook`);
  expect(made.secret.length, 'the create shows the made secret').toBeGreaterThan(20);
  expect(made.address).toContain('/api/v2/hooks/');

  // The read never carries the secret.
  const [stored] = await listInboundTriggers(page.request, scope);
  expect(stored?.state).toBe('active');
  expect(stored?.secret, 'a read must not carry the credential').toBe('');
  if (stored === undefined) return;

  const sender = await webhookSender();
  try {
    await expectCredentialAccepted(
      await sendWebhook(sender, stored, { secret: made.secret, body: '{"input":"Summarise the release notes"}' }),
      'the agent webhook with the secret the editor showed',
    );
    await expectCredentialRefused(
      await sendWebhook(sender, stored, { secret: 'not-the-secret', body: '{"input":"x"}' }),
      'the agent webhook with a wrong secret',
    );

    // Revoke from the editor, after a confirmation.
    await page.getByRole('button', { name: /^Actions for / }).click();
    await page.getByRole('menuitem', { name: 'Revoke' }).click();
    await page.getByTestId('inbound-webhook-revoke-dialog').getByRole('button', { name: 'Revoke' }).click();
    await expect.poll(async () => (await readInboundTrigger(page.request, { ...scope, id: stored.id })).state).toBe('revoked');

    await expectCredentialRefused(
      await sendWebhook(sender, stored, { secret: made.secret, body: '{"input":"x"}' }),
      'the agent webhook after the editor revoked it',
    );
  } finally {
    await sender.dispose();
  }
});

test('a GitHub-sender agent webhook is made from the editor and verifies the signed payload', async ({ page }) => {
  test.setTimeout(90_000);
  const agent = await agentWithEditorOpen(page, 'github');

  await page.getByTestId('inbound-webhook-create').click();
  await page.getByTestId('inbound-webhook-name').fill(`${AUTOTEST_PREFIX}agent-github`);
  await openMuiSelect(page.getByRole('combobox', { name: 'Sender' }));
  await page.getByRole('option', { name: 'GitHub' }).click();
  await expect(page.getByTestId('inbound-webhook-mode-hint')).toContainText(GITHUB_SIGNATURE_HEADER);
  await page.getByTestId('inbound-webhook-create-dialog').getByRole('button', { name: 'Create webhook' }).click();
  await expect(page.getByTestId('inbound-webhook-secret-once')).toBeVisible({ timeout: 15_000 });
  const secret = (await page.getByTestId('inbound-webhook-secret-value').textContent())?.trim() ?? '';
  await expect(page.getByTestId('inbound-webhook-secret-address')).toContainText('/github');
  await page.getByTestId('inbound-webhook-secret-done').click();

  const [stored] = await listInboundTriggers(page.request, { projectId: DEFAULT_PROJECT_ID, versionId: agent.versionId });
  expect(stored?.authMode, 'the GitHub sender stores the signature mode').toBe('hmac_sha256');
  if (stored === undefined) return;

  // A GitHub event carries no `input`: the agent reads the payload itself.
  const body = '{"action":"opened","pull_request":{"number":7,"title":"Fix the build"}}';
  const signature = `sha256=${createHmac('sha256', secret).update(body).digest('hex')}`;
  const sender = await webhookSender();
  try {
    await expectCredentialAccepted(
      await sender.post(`${BASE_URL}${stored.url}`, {
        headers: { 'content-type': 'application/json', [GITHUB_SIGNATURE_HEADER]: signature, 'x-github-event': 'pull_request' },
        data: body,
      }),
      'a correctly signed GitHub delivery to an agent',
    );
    // The ping GitHub sends when the webhook is saved starts no run.
    const ping = '{"zen":"Keep it logically awesome.","hook_id":1}';
    const pinged = await sender.post(`${BASE_URL}${stored.url}`, {
      headers: {
        'content-type': 'application/json',
        [GITHUB_SIGNATURE_HEADER]: `sha256=${createHmac('sha256', secret).update(ping).digest('hex')}`,
        'x-github-event': 'ping',
      },
      data: ping,
    });
    expect(pinged.status(), 'a GitHub ping is answered 204 and starts no agent run').toBe(204);
    await expectCredentialRefused(
      await sender.post(`${BASE_URL}${stored.url}`, {
        headers: { 'content-type': 'application/json', [GITHUB_SIGNATURE_HEADER]: 'sha256=00' },
        data: body,
      }),
      'a tampered signature',
    );
    await expectCredentialRefused(
      await sendWebhook(sender, stored, { secret, body }),
      'the signing secret presented as a bearer',
    );
  } finally {
    await sender.dispose();
  }
});
