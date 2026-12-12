/**
 * Journey: creating an agent from the chat composer's "+" menu (issue #867).
 *
 * Before this fix, the "+" menu's Agents/Pipelines/Toolkits submenus showed
 * no "Create new" row at all — `usePlusMenuEntities.ts`'s own doc comment
 * said so directly, and `resolveSubmenuCreateConfig` hides the row when no
 * `onCreate*` handler reaches it. This journey exercises the closed loop:
 * open the menu, create a brand-new agent through the real inline editor
 * (the same `AgentEditor` the participant rail's edit icon opens), and
 * assert the SERVER holds both a new agent row and a participant mapping
 * onto the conversation the click happened in — the same
 * "a UI click could close the menu and change nothing" discriminator
 * `chat.management.spec.ts`'s M2b journey establishes for the sibling
 * existing-entity picker.
 */
import { expect, test } from '@playwright/test';
import type { APIRequestContext, Page } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { API_BASE, AUTOTEST_PREFIX, DEFAULT_PROJECT_ID, addConversationParticipant, createAgentWithVersion, createConversation, deleteAgent, deleteConversation, fillComposer, readCallerIdentity } from '../../fixtures/api';

function uniqueName(tag: string): string {
  return `${AUTOTEST_PREFIX}${tag}-${Date.now()}`;
}

const CONVERSATION_PATH = `/elitea_core/conversation/prompt_lib/${DEFAULT_PROJECT_ID}`;

interface ParticipantRow {
  readonly id?: string | number;
  readonly entity_name?: string;
  readonly entity_meta?: { readonly id?: string | number };
}

async function readParticipants(request: APIRequestContext, conversationId: string): Promise<readonly ParticipantRow[]> {
  const response = await request.get(`${API_BASE}${CONVERSATION_PATH}/${conversationId}`);
  expect(response.status()).toBe(200);
  const body = (await response.json()) as { participants?: readonly ParticipantRow[] };
  return body.participants ?? [];
}

/** Finds the agent the server created for this journey, by name, so its id can be cleaned up — the editor's own POST response is not read directly by this test (it asserts through the SERVER's participant mapping instead, the same M2b discriminator). */
async function findCreatedAgentId(request: APIRequestContext, agentName: string): Promise<string | undefined> {
  const response = await request.get(`${API_BASE}/elitea_core/applications/prompt_lib/${DEFAULT_PROJECT_ID}?query=${agentName}`);
  if (!response.ok()) return undefined;
  const body = (await response.json()) as { rows?: readonly { id?: string | number; name?: string }[] };
  const row = (body.rows ?? []).find((r) => r.name === agentName);
  return row?.id === undefined ? undefined : String(row.id);
}

test('creating an agent from the "+" menu attaches it to the conversation the click happened in', async ({ page }) => {
  const conversationId = await createConversation(page.request, uniqueName('composercreate'));
  // Short tag: `CreateAgentForm`'s name field is capped at
  // `shared/lib/limits.ts`'s `MAX_NAME_LENGTH` (32, with an on-screen
  // "characters left" counter) and truncates on type — `uniqueName`'s own
  // `${AUTOTEST_PREFIX}${tag}-${Date.now()}` shape is 43+ chars with the
  // longer tag other journeys use, which silently saved a DIFFERENT
  // (truncated) name than `agentName` names below, so the by-name lookup
  // after creation never found it (#882 CI).
  const agentName = uniqueName('cc-agent');
  let createdAgentId: string | undefined;

  try {
    // The author and dummy exist. The create flow must add the first application.
    const baseline = await readParticipants(page.request, conversationId);
    const caller = await readCallerIdentity(page.request);
    expect(baseline.map((participant) => participant.entity_name).sort()).toEqual(['dummy', 'user']);
    expect(String(baseline.find((participant) => participant.entity_name === 'user')?.entity_meta?.id)).toBe(caller.id);

    await page.goto(`${BASE_URL}/app/chat/${conversationId}`);
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 20_000 });

    const plus = page.getByTestId('plus-menu-button');
    await expect(plus).toBeEnabled({ timeout: 20_000 });
    await plus.click();
    const agentsRow = page.getByTestId('plus-menu-agents');
    await expect(agentsRow).toBeVisible({ timeout: 10_000 });
    await agentsRow.click();

    // The submenu is populated (an existing-entity picker, per M2b) AND now
    // carries a "Create new" row — the row this fix adds.
    const createNew = page.getByTestId('plus-submenu-create-new');
    await expect(createNew, 'the Agents submenu must offer "Create new" once an onCreateAgent handler is wired').toBeVisible({ timeout: 10_000 });
    await createNew.click();

    // The real AgentEditor opens in create mode — same component/testids
    // `agents.editor.spec.ts` drives on the standalone agent-create page.
    const nameInput = page.getByTestId('agent-name-input');
    await expect(nameInput).toBeVisible({ timeout: 15_000 });
    await nameInput.fill(agentName);
    await page.getByTestId('agent-description-input').fill(`${AUTOTEST_PREFIX}created from the chat composer`);

    const saveButton = page.getByTestId('agent-save-button');
    await expect(saveButton).toBeEnabled({ timeout: 10_000 });
    await saveButton.click();

    // The attach is a SERVER-side mapping — a picker/editor that closes
    // without actually attaching anything is indistinguishable from a
    // working one on screen alone, which is why this polls the API rather
    // than asserting only that the editor closed.
    await expect
      .poll(async () => (await readParticipants(page.request, conversationId)).filter((participant) => participant.entity_name === 'application').map((participant) => participant.entity_name), {
        timeout: 20_000,
        message: 'creating an agent from the "+" menu must attach it to the conversation it was created in',
      })
      .toEqual(['application']);

    createdAgentId = await findCreatedAgentId(page.request, agentName);
    expect(createdAgentId, 'the created agent must be findable server-side by name').toBeDefined();

    const attached = await readParticipants(page.request, conversationId);
    const applications = attached.filter((participant) => participant.entity_name === 'application');
    expect(applications).toHaveLength(1);
    expect(String(applications[0]?.entity_meta?.id)).toBe(String(createdAgentId));
    expect(attached.filter((participant) => participant.entity_name !== 'application')).toEqual(baseline);
  } finally {
    await deleteConversation(page.request, conversationId);
    if (createdAgentId !== undefined) await deleteAgent(page.request, createdAgentId);
  }
});

/** "+" > Agents > Create new, then save a new agent named `agentName` in the inline editor. */
async function createAgentFromPlusMenu(page: Page, agentName: string): Promise<void> {
  const plus = page.getByTestId('plus-menu-button');
  await expect(plus).toBeEnabled({ timeout: 20_000 });
  await plus.click();
  await page.getByTestId('plus-menu-agents').click();
  await page.getByTestId('plus-submenu-create-new').click();
  const nameInput = page.getByTestId('agent-name-input');
  await expect(nameInput).toBeVisible({ timeout: 15_000 });
  await nameInput.fill(agentName);
  await page.getByTestId('agent-description-input').fill(`${AUTOTEST_PREFIX}created from the chat composer`);
  const saveButton = page.getByTestId('agent-save-button');
  await expect(saveButton).toBeEnabled({ timeout: 10_000 });
  await saveButton.click();
}

const START_RE = /\/elitea_core\/messages\/prompt_lib\/\d+\/[0-9a-f-]+/;

test('issue 3361: the agent created from the "+" menu becomes the active participant, and the next message goes to it', async ({ page }) => {
  const conversationId = await createConversation(page.request, uniqueName('cc-active'));
  const agentName = uniqueName('cc-act');
  let createdAgentId: string | undefined;
  try {
    await page.goto(`${BASE_URL}/app/chat/${conversationId}`);
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 20_000 });
    await createAgentFromPlusMenu(page, agentName);

    let agentRow: ParticipantRow | undefined;
    await expect
      .poll(async () => {
        agentRow = (await readParticipants(page.request, conversationId)).find((participant) => participant.entity_name === 'application');
        return agentRow?.id !== undefined;
      }, { timeout: 20_000, message: 'the created agent must be attached' })
      .toBe(true);
    createdAgentId = await findCreatedAgentId(page.request, agentName);

    // The composer's agent panel only shows for an active agent participant.
    await expect(page.getByTestId('chat-agent-editor-llm-settings-button')).toBeVisible({ timeout: 15_000 });

    // The next turn is addressed to the new agent's participant row. The start is not let through: this journey
    // checks the target, not a model reply.
    let startBody: { participant_id?: number } | undefined;
    await page.route(START_RE, async (route) => {
      if (route.request().method() !== 'POST') {
        await route.continue();
        return;
      }
      startBody = route.request().postDataJSON() as { participant_id?: number };
      await route.abort();
    });
    const sendButton = await fillComposer(page, 'hello new agent');
    await sendButton.click();
    await expect.poll(() => startBody?.participant_id, { timeout: 15_000 }).toBe(Number(agentRow?.id));
  } finally {
    await deleteConversation(page.request, conversationId);
    if (createdAgentId !== undefined) await deleteAgent(page.request, createdAgentId);
  }
});

test('issue 3395: an agent created from a new, unsent chat is attached to the conversation that chat becomes', async ({ page }) => {
  const agentName = uniqueName('cc-draft');
  let conversationId: string | undefined;
  let createdAgentId: string | undefined;
  try {
    await page.goto(`${BASE_URL}/app/chat`, { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 20_000 });
    await createAgentFromPlusMenu(page, agentName);

    // The draft chat becomes a real conversation, once, with the created agent on it.
    await expect(page).toHaveURL(/\/app\/chat\/[^/?#]+/, { timeout: 20_000 });
    conversationId = /\/app\/chat\/([^/?#]+)/.exec(page.url())?.[1];
    expect(conversationId).toBeDefined();
    createdAgentId = await findCreatedAgentId(page.request, agentName);
    expect(createdAgentId, 'the created agent must be findable server-side by name').toBeDefined();
    await expect
      .poll(async () => (await readParticipants(page.request, String(conversationId)))
        .filter((participant) => participant.entity_name === 'application')
        .map((participant) => String(participant.entity_meta?.id)), {
        timeout: 20_000,
        message: 'an agent created from a draft chat must be attached to the conversation the chat becomes',
      })
      .toEqual([String(createdAgentId)]);
    await expect(page.getByTestId('chat-agent-editor-llm-settings-button')).toBeVisible({ timeout: 15_000 });
  } finally {
    if (conversationId !== undefined) await deleteConversation(page.request, conversationId);
    if (createdAgentId !== undefined) await deleteAgent(page.request, createdAgentId);
  }
});

/**
 * Issue 3537: in a chat where agent A is active and has answered, an agent created from "+" > Create Agent joined the
 * chat but "To:" kept naming A and the next message went to A. The issue 3361 journey above starts from an empty
 * conversation and never met this. The transcript is served (A answered "Hello!"), so no model turn is needed; the
 * create, the "Share history from" question, the attach and the next start body are all real.
 */
test('issue 3537: an agent created from "+" in a chat where another agent answered becomes the active participant', async ({ page }) => {
  const conversationId = await createConversation(page.request, uniqueName('cc-swap'));
  const agentA = await createAgentWithVersion(page.request, uniqueName('cc-a'), { agentType: 'openai' });
  const agentName = uniqueName('cc-mk');
  let createdAgentId: string | undefined;
  try {
    await addConversationParticipant(page.request, conversationId, {
      entity_name: 'application',
      entity_meta: { id: agentA.id, project_id: DEFAULT_PROJECT_ID },
      entity_settings: { version_id: agentA.versionId },
    });
    const rowA = (await readParticipants(page.request, conversationId)).find((participant) => participant.entity_name === 'application');
    expect(rowA?.id, 'agent A must be attached').toBeDefined();
    const rowAId = String(rowA?.id);

    // Agent A was asked and answered: the history the chat opens on.
    let startBody: { participant_id?: number } | undefined;
    await page.route(START_RE, async (route) => {
      if (route.request().method() === 'POST') {
        startBody = route.request().postDataJSON() as { participant_id?: number };
        await route.abort();
        return;
      }
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
        items: [
          { id: '9201', uid: 'u-9201', role: 'user', content: 'Say hello.', conversation_id: conversationId, created_at: '2026-12-11T10:00:00Z', sent_to_id: rowAId },
          { id: '9202', uid: 'u-9202', role: 'assistant', content: 'Hello!', conversation_id: conversationId, created_at: '2026-12-11T10:00:01Z', sent_to_id: rowAId, author_participant_id: rowAId },
        ],
        total: 2, page: 0, page_size: 50, total_pages: 1,
      }) });
    });
    await page.route(/\/elitea_core\/message_traces\/prompt_lib\//, (route) =>
      route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ rows: [], total: 0 }) }),
    );

    await page.goto(`${BASE_URL}/app/chat/${conversationId}`);
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 20_000 });
    await expect(page.getByText('Hello!')).toBeVisible({ timeout: 15_000 });

    await createAgentFromPlusMenu(page, agentName);
    // The chat has messages, so the new agent asks first (owner decision 2026-12-11), then becomes active.
    await page.getByTestId('share-history-start').click({ timeout: 15_000 });

    let createdRowId: string | undefined;
    await expect
      .poll(async () => {
        const rows = await readParticipants(page.request, conversationId);
        createdRowId = rows.find((participant) => participant.entity_name === 'application' && String(participant.id) !== rowAId)?.id?.toString();
        return createdRowId !== undefined;
      }, { timeout: 20_000, message: 'the created agent must be attached' })
      .toBe(true);
    createdAgentId = await findCreatedAgentId(page.request, agentName);

    await expect(page.getByTestId('chat-floor-target'), '"To:" must name the created agent').toContainText(agentName, { timeout: 15_000 });
    const sendButton = await fillComposer(page, 'Who are you?');
    await sendButton.click();
    await expect.poll(() => startBody?.participant_id, { timeout: 15_000 }).toBe(Number(createdRowId));
  } finally {
    await deleteConversation(page.request, conversationId);
    await deleteAgent(page.request, agentA.id);
    if (createdAgentId !== undefined) await deleteAgent(page.request, createdAgentId);
  }
});
