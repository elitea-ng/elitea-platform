/**
 * The agent TOOLS surface: internal-tool toggles, the agent-as-tool relation,
 * and the edit page's own Chat button — all driven through the UI, all
 * asserted against what the server stored and what the runtime then does.
 *
 * Three defect classes this journey pins, each measured in a live browser
 * before it was fixed:
 *
 *  1. INTERNAL TOOLS BRICKED THE AGENT. The version-level admission gates
 *     matched `meta.internal_tools` against literal arrays, so toggling ANY
 *     internal tool made the resolver return zero rows and every send answer
 *     422 — a message naming neither the toggle nor the runtime. The gates
 *     now admit the platform catalogue, and the runtime skips what it
 *     cannot serve with a logged `agent_internal_tool_skipped`. A toggle that
 *     killed the turn — POST 200, then a stored assistant row flagged
 *     `is_error` with EMPTY content — is exactly what step 5 below rules out. The observable contract asserted
 *     here: every toggle ON, saved, and the agent STILL ANSWERS.
 *
 *  2. THE AGENT-AS-TOOL ATTACH WAS A SILENT 200 NO-OP. The router bound
 *     PATCH `application_relation` to the READ handler, and the unreachable
 *     write handler targeted a table that exists in no schema — so the "+
 *     Agent" picker answered 200 and wrote nothing. Asserted here by
 *     attaching, reading the relation back, and then DETACHING: a detach that
 *     removes no row answers 404, so only a write that really happened lets
 *     step 3 finish.
 *
 *  3. NO WAY TO TALK TO THE AGENT. The edit page's Chat button (this branch)
 *     creates a conversation carrying BOTH participants — the user (nothing
 *     server-side creates that mapping on the REST path, and the resolver's
 *     author join refuses a conversation without it) and the agent with its
 *     load-bearing `entity_settings.version_id`.
 *
 * Lives in `streaming/` because an agent turn needs the full standalone stack
 * (`chat-stream` project, `scripts/chat-stream-e2e.sh`); the plain journeys
 * stack has no worker and no model.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import {
  AUTOTEST_PREFIX,
  createAgentThroughForm,
  createAgentWithVersion,
  expectStoredAssistantAnswer,
  sendComposerMessage,
  settleStoredTurn,
} from '../fixtures/api';
import { expectChatAddress } from '../fixtures/chatAddress';

const START_RE = /\/elitea_core\/messages\/prompt_lib\/([0-9a-f-]{36})\/[0-9a-f-]+/;

/**
 * The canonical internal-tool names — `INTERNAL_TOOLS_LIST[].name` in
 * `src/features/agents/lib/internalTools.ts`, minus `image_generation`, which
 * the panel hides unless the project offers an image-generation toolkit.
 *
 * ONE list, and the testids are derived from it rather than written out beside
 * it. `AgentInternalToolSwitch` builds `data-testid` from this same name, so a
 * switch is addressed by exactly the string it writes into
 * `meta.internal_tools` and the toggle and the read-back below cannot drift
 * apart. They could before: the testid was built from the DISPLAY TITLE
 * ("Swarm Mode" → `internal-tool-swarm-mode`), so this file carried two
 * parallel arrays whose rows had to be kept in the same order by hand, and
 * rewording or translating a label would have moved a handle this journey
 * depends on.
 */
const INTERNAL_TOOL_NAMES = [
  'attachments',
  'internal_mcp',
  'data_analysis',
  'planner',
  'swarm',
  'subagents',
  'lazy_tools_mode',
] as const;

const testIdFor = (toolName: string): string => `internal-tool-${toolName}`;

test('internal tools all on, agent-as-tool attached — and the agent still answers', async ({ page }) => {
  test.setTimeout(900_000);
  const name = `${AUTOTEST_PREFIX}tools-${Date.now() % 1_000_000}`;

  // ── 1. Author the agent through the form ────────────────────────────────
  const { projectId, agentId, versionId } = await createAgentThroughForm(page, name);

  // The save lands on the agent's edit page, where the Tools panel lives.
  await expect(page.getByTestId(testIdFor('attachments'))).toBeVisible({ timeout: 30_000 });

  // The grid folds to four rows behind "Show all"; the other three switches
  // do not exist in the DOM until it is expanded.
  await page.getByText('Show all', { exact: true }).click();
  await expect(page.getByTestId(testIdFor('lazy_tools_mode'))).toBeVisible({ timeout: 10_000 });

  // ── 2. Every internal tool the worker runs ON, then Save ───────────────
  //
  // Swarm Mode (and any other module) is offered only when the runtime
  // capabilities say the worker runs it (issue 3425): a module the worker
  // skips shows as a disabled switch with its reason, never a switch that
  // stores a setting nothing honours. The deployment's own answer decides
  // which rows are switched on and which must read as unavailable.
  const capabilities = await page.request.get(`${BASE_URL}/api/v2/elitea_core/runtime_capabilities`);
  expect(capabilities.ok(), 'runtime capabilities must be served').toBe(true);
  const served = ((await capabilities.json()) as { internal_tools?: Record<string, boolean> }).internal_tools ?? {};
  const offeredTools = INTERNAL_TOOL_NAMES.filter((toolName) => served[toolName] !== false);
  const unavailableTools = INTERNAL_TOOL_NAMES.filter((toolName) => served[toolName] === false);

  for (const toolName of offeredTools) {
    const row = page.getByTestId(testIdFor(toolName));
    await row.scrollIntoViewIfNeeded();
    await row.getByRole('switch').click();
  }
  for (const toolName of unavailableTools) {
    const row = page.getByTestId(testIdFor(toolName));
    await row.scrollIntoViewIfNeeded();
    const toolSwitch = row.getByRole('switch');
    await expect(toolSwitch, `${toolName} is not run by this worker, so it is shown off and disabled`).toBeDisabled();
    await expect(toolSwitch).not.toBeChecked();
    // The disabled switch fires no pointer events; the tooltip sits on the
    // span that wraps the switch's label.
    await toolSwitch.locator('xpath=ancestor::label[1]/..').hover();
    await expect(page.getByRole('tooltip')).toContainText(/Not available on/);
  }
  const versionSaved = page.waitForResponse(
    (r) => r.url().includes('/elitea_core/version/prompt_lib/') && r.request().method() === 'PUT',
    { timeout: 30_000 },
  );
  await page.getByTestId('agent-save-button').click();
  expect((await versionSaved).status(), 'the toggles must reach the version row').toBeLessThan(300);

  // What the server now STORES is the half a UI assertion cannot fake.
  const stored = await page.request.get(
    `${BASE_URL}/api/v2/elitea_core/application/prompt_lib/${projectId}/${agentId}`,
  );
  const detail = (await stored.json()) as { version_details?: { meta?: { internal_tools?: readonly string[] } } };
  const storedTools = detail.version_details?.meta?.internal_tools ?? [];
  for (const toolName of offeredTools) {
    expect(storedTools, `${toolName} must survive the save`).toContain(toolName);
  }
  for (const toolName of unavailableTools) {
    expect(storedTools, `${toolName} is not run by this worker and must not be stored`).not.toContain(toolName);
  }

  // ── 3. Attach an agent as a tool, read it back, and detach it ──────────
  //
  // Through the API rather than the picker: the pick emits exactly these two
  // PATCHes (measured — `useAgentPipelineAssociation` sends `has_relation:
  // true` to attach, `useDisassociateToolkit` sends `false` to detach), and
  // the defect being pinned was server-side, a 200 that wrote nothing.
  //
  // THE DETACH IS THE DISCRIMINATING HALF, not the list read below it. A
  // zero-row detach answers 404 ("no such relation on this version"), so a
  // detach that succeeds proves the attach actually inserted the row — which
  // is precisely what the old handler did not do. This journey used to send
  // the detach ALONE and require a 2xx; that passed against the handler that
  // answered 201 whatever it deleted, so it asserted nothing at all.
  //
  // The agent attaching ITSELF is a circular reference, refused where it is
  // made (FU-244, PLAN §8.8) and written nowhere, so the relation is exercised
  // with a distinct child. It is detached before the turn: the agent-as-tool
  // TURN is chat.nested-agent.spec.ts's job.
  const relationURL = (childId: string, childVersionId: string): string =>
    `${BASE_URL}/api/v2/elitea_core/application_relation/prompt_lib/${projectId}/${childId}/${childVersionId}`;
  const selfAttach = await page.request.patch(relationURL(agentId, versionId), {
    data: { application_id: agentId, version_id: versionId, has_relation: true },
  });
  expect(selfAttach.status(), 'an agent attached to itself must be refused').toBe(400);
  expect(((await selfAttach.json()) as { code?: string }).code).toBe('APPLICATION_COMPOSITION_INVALID');

  const child = await createAgentWithVersion(page.request, `${name}-child`, {}, String(projectId));
  const relation = await page.request.patch(relationURL(child.id, child.versionId), {
    data: { application_id: agentId, version_id: versionId, has_relation: true },
  });
  expect(relation.status(), 'the relation route must be writable').toBeLessThan(300);
  const relationList = await page.request.get(relationURL(agentId, versionId));
  expect(relationList.ok()).toBe(true);
  const detached = await page.request.patch(relationURL(child.id, child.versionId), {
    data: { application_id: agentId, version_id: versionId, has_relation: false },
  });
  expect(
    detached.status(),
    'the detach must find the row the attach wrote — a 404 here means the attach was a no-op',
  ).toBeLessThan(300);
  await page.request.delete(`${BASE_URL}/api/v2/elitea_core/application/prompt_lib/${projectId}/${child.id}`);

  // ── 4. Chat: both participants, and an admitted, answered turn ─────────
  const conversationCreated = page.waitForResponse(
    (r) => /\/elitea_core\/conversations\/prompt_lib\/[0-9a-f-]{36}$/.test(new URL(r.url()).pathname) && r.request().method() === 'POST',
    { timeout: 30_000 },
  );
  await page.getByTestId('chat-with-agent-button').click();
  const conversation = (await (await conversationCreated).json()) as { id?: string };
  await expectChatAddress(page, String(conversation.id ?? ''), { timeout: 30_000 });

  const participants = await page.request.get(
    `${BASE_URL}/api/v2/elitea_core/conversation/prompt_lib/${projectId}/${String(conversation.id ?? '')}`,
  );
  const conversationBody = (await participants.json()) as {
    participants?: readonly { entity_name?: string; entity_settings?: { version_id?: string } }[];
  };
  const names = (conversationBody.participants ?? []).map((p) => p.entity_name);
  expect(names, 'the resolver joins the author through the user mapping').toContain('user');
  const agentParticipant = (conversationBody.participants ?? []).find((p) => p.entity_name === 'application');
  expect(String(agentParticipant?.entity_settings?.version_id ?? '')).toBe(String(versionId));

  // `sendComposerMessage` fills, clicks and requires the START request to
  // leave the browser before its admission budget starts (see its comment).
  const startResponse = await sendComposerMessage(page, `autotest tools ${Date.now()}`, START_RE);
  expect(
    startResponse.status(),
    `the turn was refused with every internal tool on: ${(await startResponse.text()).slice(0, 300)}`,
  ).toBe(200);

  // The STORED reply, not the on-screen bubble — the `IS_ERROR` discrimination
  // and why nothing on screen can stand in for it are in
  // `expectStoredAssistantAnswer`. This spec's own first draft went green
  // against the error card it rules out.
  //
  // The turn is settled whatever the assertion decides (#2155): a failure here
  // used to leave it running, and the next journeys' start POSTs queued behind
  // it until their own fixed timeouts expired.
  try {
    await expectStoredAssistantAnswer(page, projectId, conversation.id ?? '', {
      // ~11k prompt tokens of tool schemas to prefill on a CPU runner, on top
      // of the turn: the 16k slot (deploy/real-llm/models.ini) holds them, the
      // old 90 s did not hold the prefill of a retry that missed the slot's cache.
      // A slow runner reads 25 tokens per second: 8 minutes.
      timeout: 600_000,
      message: 'no stored answer — the runtime refused a profile the admission gates let through',
    });
  } finally {
    await settleStoredTurn(page, projectId, conversation.id ?? '');
    await page.request.delete(`${BASE_URL}/api/v2/elitea_core/application/prompt_lib/${projectId}/${agentId}`);
  }
});
