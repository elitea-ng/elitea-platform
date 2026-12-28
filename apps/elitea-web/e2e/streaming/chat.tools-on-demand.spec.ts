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
 *    approval binds the paused call. It is dispatched exactly once, under its
 *    real name, and only after the approval. That is proved on every stack
 *    from what exists on it: the model's journal (before the approval no
 *    request carries a result for the call; the request after it carries
 *    exactly one) and the transcript's tool-action row (one, named for the
 *    real operation, none for `call_tool`). The tool host's own journal is
 *    added where the worker can reach it (`MockToolSpec.reachable`);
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
  fetchMockToolSpec,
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
 * The results the model was given for the calls of this turn, not counting the
 * answer of `read_tools` (it opens with the `tools` list; the journal keeps
 * only the first 512 characters of a message, so the answer is told apart by
 * its start, not by what follows).
 */
function callResultsOf(history: readonly { readonly role: string; readonly text: string }[]): number {
  return history.filter(
    (message) => (message.role === 'tool' || message.role === 'function') && !message.text.includes('"tools"'),
  ).length;
}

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
  const { reachable } = await fetchMockToolSpec(page);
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

    // Nothing ran before the decision: no result of the call reached the
    // model, and the tool's host was not called.
    const beforeApproval = await readMockLlmJournal(page, agent.projectId);
    expect(
      beforeApproval.flatMap((entry) => (callResultsOf(entry.history) > 0 ? [entry.mode] : [])),
      'a result of the call reached the model before the approval',
    ).toEqual([]);
    expect(
      beforeApproval.map((entry) => entry.mode),
      'the model was already continued after the call, before the approval',
    ).not.toContain('tools_on_demand_resumed');
    expect(await readMockToolJournal(page), 'the tool ran before the approval').toEqual([]);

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

    // Dispatched once, under its real name. The model's journal: exactly one
    // request carries a result of the call (the one that produced the answer),
    // and it carries exactly one.
    const afterApproval = await readMockLlmJournal(page, agent.projectId);
    const continued = afterApproval.filter((entry) => entry.mode === 'tools_on_demand_resumed');
    expect(continued.length, 'the model was continued once after the approval').toBe(1);
    expect(
      callResultsOf(continued[0]?.history ?? []),
      'the request after the approval carries exactly one result for the paused call',
    ).toBe(1);
    // The tool host's journal where this stack's worker can reach it. Where it
    // cannot (its OpenAPI client is https-only), the dispatch failed in the
    // transport and the journal stays empty; the model's journal above and the
    // row below are then the proof.
    const hits = (await readMockToolJournal(page)).filter((entry) => entry.method === 'GET');
    expect(
      hits.map((entry) => entry.operation),
      reachable
        ? 'the call was dispatched but the tool was never reached, or more than once'
        : 'the tool host was reached on a stack whose worker cannot use it',
    ).toEqual(reachable ? [MOCK_TOOL_READ_OPERATION] : []);

    // ── 5. A reload keeps the history ────────────────────────────────────────
    await page.reload();
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 45_000 });
    const rows = await readStoredTranscript(page, agent.projectId, agent.conversationId);
    const answer = rows.filter((row) => row.role === 'assistant').at(-1);
    expect(answer?.content ?? '', 'the stored answer survives the reload').toContain(ON_DEMAND_SENTINEL);
    expect(answer?.content ?? '', 'the answer quotes what the real tool returned, or why it failed').toMatch(
      new RegExp(`tool ${MOCK_TOOL_READ_OPERATION} said \\S`),
    );
    await expect(page.getByTestId('chat-hitl-actions'), 'a decided pause must not come back').toHaveCount(0);

    // The tool-action row the page renders from the stored turn: one, for the
    // real operation, and none for the carrier. The rows sit in the turn's
    // thinking panel, closed once the turn settled, so every panel is opened
    // the way a reader does (a click on an open one would close it).
    const thoughtSummaries = page
      .getByTestId('chat-answer-thought-accordion')
      .getByRole('button', { name: /(Worked|Thought) for/ });
    const realRows = page.locator(
      `[data-testid="chat-tool-action"][data-tool-action-name="${MOCK_TOOL_READ_OPERATION}"]`,
    );
    await expect(thoughtSummaries.last(), 'the stored turn rendered no thinking panel').toBeVisible({
      timeout: 60_000,
    });
    await expect
      .poll(
        async () => {
          for (const summary of await thoughtSummaries.all()) {
            try {
              if ((await summary.getAttribute('aria-expanded')) !== 'true') {
                await summary.click({ timeout: 5_000 });
              }
            } catch {
              // A re-render detached the node; the next tick addresses its replacement.
            }
          }
          return realRows.count();
        },
        { timeout: 60_000, message: 'the stored turn shows no tool-action row for the real operation' },
      )
      .toBe(1);
    await expect(
      page.locator('[data-testid="chat-tool-action"][data-tool-action-name="call_tool"]'),
      'the carrier tool must have no row of its own',
    ).toHaveCount(0);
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
