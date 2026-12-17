/**
 * DWIKI-016 — an agent asks a wiki through the provider bridge (#3992), and
 * the chat shows the source it cites as a chip (#3993).
 *
 * THE PATH UNDER TEST is the one no other journey reaches: the Rust worker
 * materializes the agent's `wikis_query` toolkit from elitea-main's listing
 * (`InternalToolService.ListProviderTools`), the model calls `ask`, the worker
 * sends the call over the platform listener (`InvokeProviderTool`), elitea-main
 * runs the DeepWiki facade's invoke and poll in process as the member, and the
 * fixture engine answers. Before the bridge the worker left the toolkit out
 * and the model had no `ask` tool to call.
 *
 * THE MARKER RIDES THE QUESTION. The fixture engine answers `ask` with
 * "Fixture answer to: <question>", and the mock model's continuation quotes
 * the tool result verbatim (`[[mock:call_tool …]]`), so a question carrying
 * `<wiki_page: …>` comes back in the answer as a marker that only the TOOL'S
 * result put there: the user's own message is not the answer.
 *
 * `deepwiki-stack` only (PROVIDER_BACKED_JOURNEYS): the facade is composed on
 * the full standalone stack alone, in project 90200, against the seeded
 * `Wikis` toolkit 9001.
 */
import { expect, test } from '@playwright/test';

import {
  API_BASE,
  AUTOTEST_PREFIX,
  MOCK_CALL_TOOL_SENTINEL,
  callToolWithArgumentsPrompt,
  createAgentWithVersion,
  deleteConversation,
  expectStoredAssistantAnswer,
  fillComposer,
  readCallerIdentity,
  readStoredTranscript,
} from '../../fixtures/api';
import { SEEDED, openDeepWiki } from './helpers';

/** The deterministic model, as the streaming journeys pin it. */
const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'vllm/E2E-MOCK-MODEL';

/** The message-start route the composer posts to. */
const START_RE = /\/elitea_core\/messages\/prompt_lib\/(\d+)\/[0-9a-f-]+/;

/** The page and section the question names, so the fixture's answer cites them. */
const CITED_PAGE = SEEDED.readOnly.pageId;
const CITED_SLUG = 'flow';

test.describe('DeepWiki from an agent', () => {
  test.setTimeout(300_000);

  test('DWIKI-016: an agent asks the wiki and the answer shows a wiki chip', async ({ page }) => {
    const request = page.request;
    const projectId = SEEDED.projectId;
    const suffix = String(Date.now() % 1_000_000);
    const toolkitName = `${AUTOTEST_PREFIX}wikisq-${suffix}`;
    const agentName = `${AUTOTEST_PREFIX}wikiagent-${suffix}`;
    const caller = await readCallerIdentity(request);

    let toolkitId = '';
    let agentId = '';
    let conversationId = '';
    try {
      // ── 1. A wikis_query toolkit over the seeded wiki ──────────────────
      const toolkit = await request.post(`${API_BASE}/elitea_core/tools/prompt_lib/${projectId}`, {
        data: {
          name: toolkitName,
          type: 'wikis_query',
          settings: {
            wikis_toolkit: Number(SEEDED.readOnly.toolkitId),
            llm_model: 'gpt-4o-mini',
            selected_tools: ['ask'],
          },
        },
      });
      expect(toolkit.status(), `the wikis_query toolkit must be creatable: ${(await toolkit.text()).slice(0, 300)}`).toBe(
        201,
      );
      toolkitId = String(((await toolkit.json()) as { id?: unknown }).id ?? '');
      expect(toolkitId).not.toBe('');

      // ── 2. An agent on the mock model, with the toolkit attached ───────
      const agent = await createAgentWithVersion(
        request,
        agentName,
        {
          instructions: 'You are an autotest agent. Call the tools you are asked to call.',
          model: { modelName: MOCK_MODEL },
        },
        projectId,
      );
      agentId = agent.id;
      const attached = await request.patch(`${API_BASE}/elitea_core/tool/prompt_lib/${projectId}/${toolkitId}`, {
        data: {
          entity_version_id: Number(agent.versionId),
          entity_id: Number(agent.id),
          entity_type: 'agent',
          has_relation: true,
        },
      });
      expect(attached.status(), `the toolkit must attach: ${(await attached.text()).slice(0, 300)}`).toBeLessThan(300);

      // ── 3. A conversation with the agent ────────────────────────────────
      const conversation = await request.post(`${API_BASE}/elitea_core/conversations/prompt_lib/${projectId}`, {
        data: { name: `${AUTOTEST_PREFIX}wikiconv-${suffix}`, is_private: true },
      });
      expect(conversation.status()).toBe(201);
      conversationId = String(((await conversation.json()) as { id?: unknown }).id ?? '');
      const participants = await request.post(
        `${API_BASE}/elitea_core/participants/prompt_lib/${projectId}/${conversationId}`,
        {
          data: [
            {
              entity_name: 'application',
              entity_meta: { id: agent.id, project_id: Number(projectId), name: agentName },
              entity_settings: { version_id: agent.versionId },
            },
            { entity_name: 'user', entity_meta: { id: Number(caller.id) } },
          ],
        },
      );
      expect(participants.status()).toBe(200);

      // ── 4. The turn: a scripted call to the wiki's `ask` ───────────────
      await openDeepWiki(page, `/app/chat/${conversationId}`);
      await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 45_000 });
      const send = await fillComposer(
        page,
        callToolWithArgumentsPrompt(
          'ask',
          { question: `Where is <wiki_page: ${CITED_PAGE}#${CITED_SLUG}> described?` },
          'autotest: ask the wiki',
        ),
      );
      const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', {
        timeout: 60_000,
      });
      await send.click();
      expect((await started).status(), 'the turn must be admitted').toBe(200);

      await expectStoredAssistantAnswer(page, projectId, conversationId, {
        timeout: 240_000,
        message: 'the wiki turn produced no stored answer',
      });
      const answer = (await readStoredTranscript(page, projectId, conversationId))
        .filter((row) => row.role === 'assistant')
        .map((row) => row.content)
        .join('\n');
      // The fixture engine's own answer, quoted by the mock: `ask` ran on the
      // provider, not a text reply that never called it.
      expect(answer, 'the answer must quote the wiki tool result').toContain('Fixture answer to:');
      expect(answer).toContain(MOCK_CALL_TOOL_SENTINEL);

      // ── 5. The Sources row: a wiki chip that opens the cited section ───
      const sources = page.getByTestId('answer-sources');
      await expect(sources, 'the answer must show its Sources row').toBeVisible({ timeout: 30_000 });
      const chip = sources.getByRole('link', { name: /router › flow/ });
      await expect(chip).toBeVisible();
      await expect(chip).toHaveAttribute(
        'href',
        new RegExp(`/deepwiki/${toolkitId}\\?page=${encodeURIComponent(CITED_PAGE)}#${CITED_SLUG}$`),
      );
    } finally {
      if (conversationId !== '') {
        await deleteConversation(request, conversationId, projectId).catch(() => {});
      }
      if (agentId !== '') {
        await request.delete(`${API_BASE}/elitea_core/application/prompt_lib/${projectId}/${agentId}`).catch(() => {});
      }
      if (toolkitId !== '') {
        await request.delete(`${API_BASE}/elitea_core/tool/prompt_lib/${projectId}/${toolkitId}`).catch(() => {});
      }
    }
  });
});
