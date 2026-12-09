/**
 * Journey: an agent's run-history tab (issues #868, 3402).
 *
 * The History tab on the agent editor (`EditApplicationEditorTabs`) is the
 * editor Test scope, the same as the pipeline History (issue 3402, owner
 * decision 2026-12-09): it lists the runs of the agent's own Test chat.
 * Ordinary chats that carried the agent are NOT listed. Before the fix the
 * tab listed exactly those conversations, so the Test chat's runs never
 * appeared.
 *
 * Seeds an ordinary conversation that carries the agent as its sole
 * participant (the `entity_name=application`/`entity_meta_id` shape the old
 * History read), confirms the server does list it for that filter, and
 * asserts the History tab does not: with no Test run yet it shows its empty
 * state.
 */
import { expect, test } from '@playwright/test';
import type { APIRequestContext } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import {
  API_BASE,
  AUTOTEST_PREFIX,
  DEFAULT_PROJECT_ID,
  createAgent,
  createConversation,
  deleteAgent,
  deleteConversation,
} from '../../fixtures/api';

function uniqueName(tag: string): string {
  return `${AUTOTEST_PREFIX}${tag}-${Date.now()}`;
}

interface ConversationSummary {
  readonly id: number | string;
  readonly name: string;
}

/** Attach the agent as the conversation's sole participant — the same shape chat.management.spec.ts's M2 establishes. */
async function attachAgentParticipant(
  request: APIRequestContext,
  conversationId: string,
  agent: { readonly id: string; readonly versionId: string },
): Promise<void> {
  const response = await request.post(
    `${API_BASE}/elitea_core/participants/prompt_lib/${DEFAULT_PROJECT_ID}/${conversationId}`,
    {
      data: [
        {
          entity_name: 'application',
          entity_meta: { id: agent.id, project_id: DEFAULT_PROJECT_ID },
          entity_settings: { version_id: agent.versionId },
        },
      ],
    },
  );
  expect(
    response.status(),
    `attaching the agent participant must succeed: ${(await response.text()).slice(0, 300)}`,
  ).toBe(200);
}

/** The server's own answer for this agent's run history — what the UI is checked against. */
async function readAgentConversations(
  request: APIRequestContext,
  agentId: string,
): Promise<readonly ConversationSummary[]> {
  const response = await request.get(
    `${API_BASE}/elitea_core/conversations/prompt_lib/${DEFAULT_PROJECT_ID}` +
      `?entity_name=application&entity_meta_id=${agentId}&limit=50`,
  );
  expect(response.status()).toBe(200);
  const body = (await response.json()) as { rows?: readonly ConversationSummary[] };
  return body.rows ?? [];
}

test('issue 3402: agent History lists Test chat runs only, not an ordinary chat that used the agent', async ({ page }) => {
  const agentName = uniqueName('runhist-agent');
  const agent = await createAgent(page.request, agentName);
  const conversationName = uniqueName('runhist-convo');
  const conversationId = await createConversation(page.request, conversationName);

  await attachAgentParticipant(page.request, conversationId, agent);

  try {
    // The ordinary conversation is real and the server lists it for the agent.
    const serverRows = await readAgentConversations(page.request, agent.id);
    expect(serverRows.map((r) => String(r.id))).toContain(conversationId);

    await page.goto(`${BASE_URL}/app/agents/all/${agent.id}`);
    const tabs = page.getByTestId('edit-application-editor-tabs');
    await expect(tabs).toBeVisible({ timeout: 20_000 });

    await page.getByTestId('edit-application-tab-history').click();

    const panel = page.getByTestId('run-history-panel');
    await expect(panel).toBeVisible({ timeout: 20_000 });
    await expect(panel.getByText('No runs yet', { exact: true })).toBeVisible({ timeout: 20_000 });
    await expect(panel.getByText(conversationName)).toHaveCount(0);
    await expect(panel.getByTestId('run-history-row')).toHaveCount(0);
  } finally {
    await deleteConversation(page.request, conversationId);
    await deleteAgent(page.request, agent.id);
  }
});
