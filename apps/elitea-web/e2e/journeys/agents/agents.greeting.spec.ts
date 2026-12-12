/**
 * The agent's greeting, where people meet it.
 *
 * Issue 3551: "Chat with agent" opened a chat with no active participant. The
 * send and "To:" resolved to the agent, but the welcome message and the
 * starter tiles were read from the active participant only, so the empty chat
 * showed neither.
 *
 * Issue 3582: the Marketplace listing joined a multi-line welcome into one
 * paragraph while collapsed, so the 8-line clamp never cut it and "Show more"
 * never appeared.
 */
import { expect, test, type APIRequestContext } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { neverOnLiveTarget } from '../../fixtures/deployment';
import {
  API_BASE,
  AUTOTEST_PREFIX,
  DEFAULT_PROJECT_ID,
  PUBLISHABLE_TAGS,
  deleteAgent,
  deleteConversation,
  unpublishAllVersions,
} from '../../fixtures/api';

const STARTERS = ['Say hello', 'Tell me a fact', 'Give me a tip', 'Summarise yourself'];

interface Agent {
  readonly id: string;
  readonly versionId: string;
}

async function createGreeter(request: APIRequestContext, name: string, welcome: string): Promise<Agent> {
  const created = await request.post(`${API_BASE}/elitea_core/applications/prompt_lib/${DEFAULT_PROJECT_ID}`, {
    data: {
      name,
      description: `${name} greets people who open a chat with it.`,
      versions: [
        {
          name: 'base',
          agent_type: 'openai',
          instructions: 'You greet the user warmly and answer short questions about the product.',
          welcome_message: welcome,
          conversation_starters: STARTERS,
          tags: [...PUBLISHABLE_TAGS],
          meta: { category: 'Development' },
        },
      ],
    },
  });
  expect(created.ok(), `the agent was not created: ${(await created.text()).slice(0, 300)}`).toBe(true);
  const body = (await created.json()) as { id?: unknown; version_details?: { id?: unknown } };
  return { id: String(body.id ?? ''), versionId: String(body.version_details?.id ?? '') };
}

const created: string[] = [];
const conversations: string[] = [];

test.afterEach(async ({ request }) => {
  for (const id of conversations.splice(0)) await deleteConversation(request, id).catch(() => undefined);
  for (const id of created.splice(0)) {
    await unpublishAllVersions(request, id).catch(() => undefined);
    await deleteAgent(request, id).catch(() => undefined);
  }
});

test('Chat with agent opens a chat that shows the welcome message and the four starter tiles', async ({
  page,
  request,
}) => {
  test.setTimeout(90_000);
  const name = `${AUTOTEST_PREFIX}greeter-${String(Date.now()).slice(-7)}`;
  const welcome = `Hi from ${name}`;
  const agent = await createGreeter(request, name, welcome);
  created.push(agent.id);

  await page.goto(`${BASE_URL}/app/agents/all/${agent.id}`);
  await page.getByTestId('chat-with-agent-button').click();
  await page.waitForURL(/\/app\/chat\/\d+(?:[/?#]|$)/, { timeout: 45_000 });
  conversations.push(/\/app\/chat\/(\d+)/.exec(page.url())?.[1] ?? '');

  await expect(page.getByTestId('chat-agent-welcome-message'), 'the empty chat must show the agent welcome').toHaveText(
    welcome,
    {
      timeout: 30_000,
    },
  );
  for (const starter of STARTERS) {
    await expect(page.getByText(starter, { exact: true }), `the starter "${starter}" must be a tile`).toBeVisible();
  }
});

test('a 13-line Marketplace welcome keeps its lines and is clamped with Show more', async ({ page, request }) => {
  test.setTimeout(120_000);
  neverOnLiveTarget("publishes into the deployment's public catalogue");
  const name = `${AUTOTEST_PREFIX}welcome-lines-${String(Date.now()).slice(-7)}`;
  const lines = Array.from({ length: 12 }, (_, index) => `Welcome line ${index + 1} of the team.`);
  const agent = await createGreeter(request, name, [...lines, 'WELCOME-END'].join('\n'));
  created.push(agent.id);
  const published = await request.post(
    `${API_BASE}/elitea_core/publish/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.versionId}`,
    {
      data: { version_name: `rel${String(Date.now()).slice(-6)}` },
    },
  );
  expect(published.status(), `the publish was refused: ${(await published.text()).slice(0, 300)}`).toBe(200);

  let listingId = '';
  await expect
    .poll(
      async () => {
        const search = await request.get(
          `${API_BASE}/elitea_core/marketplace_listings/prompt_lib/${DEFAULT_PROJECT_ID}?kind=agent&query=${name}`,
        );
        if (!search.ok()) return '';
        const rows = ((await search.json()) as { rows?: readonly { id?: string; name?: string }[] }).rows ?? [];
        listingId = rows.find((row) => row.name === name)?.id ?? '';
        return listingId;
      },
      { timeout: 30_000, message: 'the published agent never reached the Marketplace search' },
    )
    .not.toBe('');

  await page.goto(`${BASE_URL}/app/marketplace/agents/${listingId}`);
  const text = page.getByTestId('agent-welcome-message-text');
  await expect(text).toBeVisible({ timeout: 30_000 });
  await expect(text).toHaveCSS('white-space', 'pre-wrap');
  const showMore = page.getByTestId('agent-welcome-message-show-more');
  await expect(showMore, 'a 13-line welcome is cut by the 8-line clamp').toBeVisible({ timeout: 15_000 });
  await showMore.click();
  await expect(page.getByText('WELCOME-END', { exact: false })).toBeVisible();
  await expect(showMore).toHaveText(/Show less/);
});
