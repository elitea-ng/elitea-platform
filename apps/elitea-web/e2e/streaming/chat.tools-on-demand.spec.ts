/**
 * TOOLS ON DEMAND (ADR-0073): an agent with many tools sends the model a
 * short index instead of every definition, the model reads the definition it
 * needs and runs the tool through `call_tool`, and everything a person sees
 * and decides is about the REAL tool.
 *
 * What this journey proves, in the browser, that the worker's unit tests
 * cannot:
 *  - the first request of the turn offered `call_tool` and `read_tools` and
 *    did NOT offer the toolkit's operation (the mock's journal records the
 *    function names each request offered) — so the turn ran deferred;
 *  - the approval card names the REAL operation, never `call_tool`, and the
 *    approval binds the paused call and runs the tool exactly once (the mock
 *    tool API's journal);
 *  - the stored history keeps the exchange after a reload.
 *
 * The mock model follows `[[mock:tools_on_demand <tool> <arguments>]]`
 * (`deploy/mock-llm/server.py`): `read_tools`, then `call_tool`, then an
 * answer ending in `MOCKONDEMANDEND`. When the request does not offer
 * `call_tool` it calls the tool by its name, so the journey also tells a
 * stack that did not defer from one that did.
 */
import { expect, test } from '@playwright/test';

import {
  API_BASE,
  EMPTY_TOOLKIT_GUARDRAILS,
  MOCK_TOOL_READ_OPERATION,
  clearMockLlmJournal,
  clearMockToolJournal,
  createMockToolAgent,
  expectStoredAssistantAnswer,
  fillComposer,
  readMockLlmJournal,
  readMockToolJournal,
  readStoredHitlInterrupt,
  readStoredTranscript,
  setToolkitGuardrails,
} from '../fixtures/api';

const START_RE = /\/elitea_core\/messages\/prompt_lib\/([0-9a-f-]{36})\/[0-9a-f-]+/;
const CONTINUE_RE = /\/elitea_core\/continue_predict\/prompt_lib\/([0-9a-f-]{36})\/[0-9a-f-]+/;
const ON_DEMAND_SENTINEL = 'MOCKONDEMANDEND';
const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'vllm/E2E-MOCK-MODEL';

/**
 * Every module that binds tools of the worker's own, so that the definitions
 * of the agent are large enough for the automatic rule to defer them.
 */
const MANY_TOOLS = [
  'ask_user',
  'skills_builder',
  'project_context_builder',
  'planner',
  'attachments',
  'subagents',
  'internal_mcp',
  'swarm',
] as const;

test.afterEach(async () => {
  // Restored on failure too: the policy is global to the stack.
  await setToolkitGuardrails(EMPTY_TOOLKIT_GUARDRAILS);
});

test('a deferred tool runs through call_tool, is approved as the real tool, and the history survives a reload', async ({
  page,
}) => {
  test.setTimeout(360_000);
  const suffix = String(Date.now() % 1_000_000);
  await clearMockToolJournal(page);
  await clearMockLlmJournal(page);
  const agent = await createMockToolAgent(page, 'ondemand');
  try {
    // ── 1. Many tools, the mock model, and the read-only operation sensitive ──
    const stored = await page.request.get(
      `${API_BASE}/elitea_core/application/prompt_lib/${agent.projectId}/${agent.agentId}`,
    );
    const storedMeta =
      ((await stored.json()) as { version_details?: { meta?: Record<string, unknown> } }).version_details?.meta ?? {};
    const pinned = await page.request.put(
      `${API_BASE}/elitea_core/version/prompt_lib/${agent.projectId}/${agent.agentId}/${agent.versionId}`,
      {
        data: {
          meta: { ...storedMeta, internal_tools: [...MANY_TOOLS] },
          llm_settings: { model_name: MOCK_MODEL },
        },
      },
    );
    expect(pinned.status(), `the version must accept the tools: ${(await pinned.text()).slice(0, 300)}`).toBeLessThan(
      300,
    );
    await setToolkitGuardrails({
      ...EMPTY_TOOLKIT_GUARDRAILS,
      sensitive_tools: { openapi: [MOCK_TOOL_READ_OPERATION] },
    });

    // ── 2. The turn ──────────────────────────────────────────────────────────
    const send = await fillComposer(
      page,
      `[[mock:tools_on_demand ${MOCK_TOOL_READ_OPERATION} {}]] read the status ${suffix}`,
    );
    const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', {
      timeout: 60_000,
    });
    await send.click();
    expect((await started).status(), 'the turn was refused').toBe(200);

    // ── 3. The approval card names the real operation ────────────────────────
    const card = page.getByTestId('chat-hitl-actions').last();
    await expect(card, 'the call_tool call must pause on the real tool').toBeVisible({ timeout: 180_000 });
    await expect(card).toContainText(MOCK_TOOL_READ_OPERATION);
    await expect(card, 'a person must never read the carrier tool on the card').not.toContainText('call_tool');
    const interrupt = await readStoredHitlInterrupt(page, agent.projectId, agent.conversationId);
    expect(interrupt.tool_name, 'the pause is on the real tool').toBe(MOCK_TOOL_READ_OPERATION);

    // The turn ran deferred: the model was offered the two tools and not the
    // operation itself.
    const offered = (await readMockLlmJournal(page, agent.projectId)).map((entry) => entry.tools);
    const first = offered.find((tools) => tools.includes('read_tools'));
    expect(first, 'no request offered read_tools: the tools were not deferred').toBeDefined();
    expect(first, 'the first request offered call_tool').toContain('call_tool');
    expect(first, 'a deferred tool is not offered by name').not.toContain(MOCK_TOOL_READ_OPERATION);

    // ── 4. Approve: the exact paused call, run once ──────────────────────────
    const approved = page.waitForResponse((r) => CONTINUE_RE.test(r.url()) && r.request().method() === 'POST', {
      timeout: 60_000,
    });
    await card.getByTestId('sensitive-action-authorize-button').click();
    const response = await approved;
    expect(response.status(), `the approval was refused: ${(await response.text()).slice(0, 300)}`).toBe(200);
    const body = JSON.parse(response.request().postData() ?? '{}') as {
      hitl_decisions?: readonly { tool_call_id?: string; action?: string }[];
    };
    expect(body.hitl_decisions?.[0]?.tool_call_id, 'the approval binds the paused call').toBe(interrupt.tool_call_id);
    expect(body.hitl_decisions?.[0]?.action).toBe('approve');

    await expectStoredAssistantAnswer(page, agent.projectId, agent.conversationId, {
      timeout: 180_000,
      message: 'the approved call_tool never produced an answer quoting the tool',
      contains: ON_DEMAND_SENTINEL,
    });
    const calls = (await readMockToolJournal(page)).filter((entry) => JSON.stringify(entry).includes(MOCK_TOOL_READ_OPERATION));
    expect(calls.length, 'the approved tool ran exactly once').toBe(1);

    // ── 5. A reload keeps the history ────────────────────────────────────────
    await page.reload();
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 45_000 });
    const rows = await readStoredTranscript(page, agent.projectId, agent.conversationId);
    const answer = rows.filter((row) => row.role === 'assistant').at(-1);
    expect(answer?.content ?? '', 'the stored answer survives the reload').toContain(ON_DEMAND_SENTINEL);
    expect(
      rows.filter((row) => row.isError).map((row) => row.content.slice(0, 200)),
      'no row may be an error',
    ).toEqual([]);
    expect(
      rows.map((row) => row.content).join('\n'),
      'the carrier tool is never part of what a person reads',
    ).not.toContain('call_tool');
  } finally {
    await agent.dispose();
  }
});
