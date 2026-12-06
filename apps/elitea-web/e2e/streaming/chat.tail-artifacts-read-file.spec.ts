/**
 * The Artifact toolkit's READ path and its size limit — the
 * `artifacts/artifacts-toolkit-read-file` onetest folder's agent-path cases.
 *
 * The folder's claim is a pair: a file under the agent path's 200,000-character
 * cap comes back IN FULL (the old 60k limit no longer blocks it), and a file
 * over the cap comes back as the size-limit error string rather than as
 * truncated content that reads like the whole file. Both halves matter and
 * only asserting one of them is how a cap that never fires, or one that fires
 * at the wrong threshold, stays invisible.
 *
 * ─────────────────────────────────────────────────────────────────────────────
 * THE NATIVE WORKER HAS THE FAMILY (#906)
 * ─────────────────────────────────────────────────────────────────────────────
 * `artifact` used to be absent from the native worker's `supported_tool_types`:
 * the toolkit was skipped at assembly (`agent_toolkit_skipped
 * reason_code=unsupported_toolkit_family`) and `read_file` was never
 * dispatched, so neither half of the size contract was observable there. #906
 * closed that — the family lives in
 * `services/elitea-worker-rust/src/toolkits/families/artifact/`, acts under the
 * live execution claim against main's private content listener, and enforces
 * the SAME 200,000-character agent-path cap with the SAME structured
 * `content_too_large` refusal the SDK produced. So the CAP case below runs.
 *
 * THE FULL-READ CASE WAS BLOCKED ONE LAYER DOWN, and #956 closed that too. An
 * 80k-character tool RESULT does not fit one output frame, and the runtime
 * used to REFUSE it there (at `MAX_TOOL_EVENT_VALUE_BYTES`).
 * The frame bound is unchanged — it is the runtime limits conformance
 * document's `max_output_frame_bytes`, under the bus message bound — and an
 * oversized result is now emitted as an ordered sequence of chunk events that
 * elitea-main reassembles onto the stored tool call
 * (`internal/transport/runtimegrpc/nodeevent/tool_output_chunk.go`). So BOTH
 * cases below now run for real.
 *
 * The calls below are SCRIPTED with the SDK's own argument shape (`filename`)
 * rather than left for a model to invent; the native family mirrors those
 * names deliberately.
 *
 * ─────────────────────────────────────────────────────────────────────────────
 * WHAT IS PORTED HERE AND WHAT IS NOT
 * ─────────────────────────────────────────────────────────────────────────────
 * The AGENT path only. The folder's other rows run `read_file` through a
 * Pipeline Toolkit Node, a Pipeline Code Node and the Toolkit "Test Settings"
 * panel; none of those has a composed use case on this stack (see
 * S/tail/not-applicable.md), and a test that could not dispatch the call on
 * either leg would assert nothing on either.
 *
 * The file is uploaded through the REAL Artifacts API — the same backend the
 * Artifacts page drives — so the "upload it on the Artifacts page, then read
 * it with an agent" shape of ELITEA-0354 is end to end rather than seeded
 * behind the product's back.
 */
import { expect, test, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import {
  AUTOTEST_PREFIX,
  MOCK_CALL_TOOL_SENTINEL,
  callToolWithArgumentsPrompt,
  createAgentWithVersion,
  expectStoredAssistantAnswer,
  fillComposer,
  readCallerIdentity,
  readCallerPersonalProjectId,
  readStoredTranscript,
} from '../fixtures/api';

const API = `${BASE_URL}/api/v2`;

/** Matched WITHOUT a project id: the chat persona works inside its own personal project (#290). */
const START_RE = /\/elitea_core\/messages\/prompt_lib\/(\d+)\/[0-9a-f-]+/;

/** The model the standalone stack seeds; overridable for the real-model lane. */
const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'vllm/E2E-MOCK-MODEL';

/** The SDK's artifact-toolkit tool names, as `chat.artifacts-toolkit.spec.ts` lists them. */
const ARTIFACT_TOOL_NAMES = [
  'list_files',
  'create_file',
  'read_file',
  'read_multiple_files',
  'get_file_metadata',
  'delete_file',
  'append_data',
  'create_new_bucket',
] as const;

/**
 * How the agent path reports a read above the cap.
 *
 * The folder quotes a bare string — `[Content has N lines and exceeds size
 * limit. Use partial read options.]` — and the toolkit has since replaced it
 * with a STRUCTURED refusal (measured on the retired Python worker; the native
 * family mirrors it):
 *
 *   {'__result_status__': 'content_too_large', … 'read_limits':
 *    {'max_output_chars': 200000, 'full_read_allowed': False},
 *    'context': {'limit_chars': 200000, 'actual_chars': 300000,
 *    'requested': 'full file read'}, 'total_lines': 4167}
 *
 * which is strictly better (it names the limit, the actual size and the way
 * to read a slice). Both spellings are accepted so the assertion is about the
 * CONTRACT — the read is refused, and refused for size — rather than about a
 * message that has already changed once.
 */
const SIZE_LIMIT_MARK = /content_too_large|exceeds size limit/;
/** The cap itself, which the structured refusal names and the prose one does not. */
const SIZE_LIMIT_CHARS = '200000';

/** A file of `size` characters whose every 64-character window is unique-ish. */
function filler(size: number, token: string): string {
  const line = `${token} the quick brown fox jumps over the lazy dog 0123456789\n`;
  return line.repeat(Math.ceil(size / line.length)).slice(0, size);
}

interface ArtifactAgentFixture {
  readonly projectId: string;
  readonly bucketName: string;
  readonly toolkitId: string;
  readonly agentId: string;
  readonly conversationId: string;
  readonly dispose: () => Promise<void>;
}

/**
 * A real bucket, an `artifact` toolkit pointing at it, an agent with the
 * toolkit attached, and a conversation the agent participates in.
 *
 * The toolkit is created over the API with the type's own stored schema
 * (`bucket` + `selected_tools`) — the same shape and the same route
 * `chat.artifacts-toolkit.spec.ts` uses, which is the evidence that CREATING
 * and ATTACHING one both work and that materialization is the layer that does
 * not.
 */
async function setUpArtifactAgent(page: Page, label: string): Promise<ArtifactAgentFixture> {
  const suffix = `${String(Date.now() % 1_000_000)}${label}`;
  const bucketName = `autotest-artrd-${suffix}`;
  const toolkitName = `${AUTOTEST_PREFIX}artrd-${suffix}`;
  const agentName = `${AUTOTEST_PREFIX}artrdagent-${suffix}`;

  const projectId = await readCallerPersonalProjectId(page.request);
  expect(projectId, 'this persona must work inside its own project').not.toBe('');
  const caller = await readCallerIdentity(page.request);

  const bucketCreated = await page.request.post(`${API}/artifacts/buckets/${projectId}`, {
    data: { name: bucketName },
  });
  expect(
    [200, 201, 409],
    `the artifacts bucket must be creatable: ${(await bucketCreated.text()).slice(0, 300)}`,
  ).toContain(bucketCreated.status());

  const toolkitCreated = await page.request.post(`${API}/elitea_core/tools/prompt_lib/${projectId}`, {
    data: {
      name: toolkitName,
      type: 'artifact',
      settings: { bucket: bucketName, selected_tools: [...ARTIFACT_TOOL_NAMES] },
    },
  });
  expect(
    toolkitCreated.status(),
    `the artifact toolkit must be creatable: ${(await toolkitCreated.text()).slice(0, 300)}`,
  ).toBe(201);
  const toolkitId = String(((await toolkitCreated.json()) as { id?: unknown }).id ?? '');

  const agent = await createAgentWithVersion(
    page.request,
    agentName,
    {
      instructions: 'You are an autotest agent. Read the files you are asked to read.',
      model: { modelName: MOCK_MODEL },
    },
    projectId,
  );

  const attached = await page.request.patch(`${API}/elitea_core/tool/prompt_lib/${projectId}/${toolkitId}`, {
    data: {
      entity_version_id: Number(agent.versionId),
      entity_id: Number(agent.id),
      entity_type: 'agent',
      has_relation: true,
    },
  });
  expect(
    attached.status(),
    `the toolkit must attach to the agent version: ${(await attached.text()).slice(0, 300)}`,
  ).toBeLessThan(300);

  const created = await page.request.post(`${API}/elitea_core/conversations/prompt_lib/${projectId}`, {
    data: { name: `${AUTOTEST_PREFIX}artrdconv-${suffix}`, is_private: true },
  });
  expect(created.status(), `the conversation must be created: ${(await created.text()).slice(0, 300)}`).toBe(201);
  const conversationId = String(((await created.json()) as { id?: unknown }).id ?? '');

  const participants = await page.request.post(
    `${API}/elitea_core/participants/prompt_lib/${projectId}/${conversationId}`,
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
  expect(
    participants.status(),
    `the participants must be added: ${(await participants.text()).slice(0, 300)}`,
  ).toBe(200);

  await page.goto(`${BASE_URL}/app/chat/${conversationId}`);
  await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 45_000 });

  return {
    projectId,
    bucketName,
    toolkitId,
    agentId: agent.id,
    conversationId,
    dispose: async (): Promise<void> => {
      await page.request.delete(`${API}/elitea_core/application/prompt_lib/${projectId}/${agent.id}`);
      await page.request.delete(`${API}/elitea_core/tool/prompt_lib/${projectId}/${toolkitId}`);
    },
  };
}

/**
 * Upload one file into the bucket over the REAL Artifacts API, and read the
 * listing back.
 *
 * Read back rather than trusted: an upload that answered 2xx and stored
 * nothing would make every assertion afterwards a statement about an empty
 * bucket, and "the agent could not read the file" would look like the size
 * contract failing rather than like the file never being there.
 */
async function uploadArtifact(
  page: Page,
  projectId: string,
  bucketName: string,
  fileName: string,
  content: string,
): Promise<void> {
  // `/artifacts/objects/…`, with `overwrite=true` so a re-run replaces the
  // object instead of 409-ing — the same route and the same flag
  // `e2e/journeys/artifacts/artifacts.lifecycle.spec.ts` drives.
  const uploaded = await page.request.post(
    `${API}/artifacts/objects/${projectId}/${bucketName}?overwrite=true`,
    { multipart: { file: { name: fileName, mimeType: 'text/plain', buffer: Buffer.from(content, 'utf8') } } },
  );
  expect(uploaded.status(), `the artifact must upload: ${(await uploaded.text()).slice(0, 300)}`).toBe(201);
  expect(
    ((await uploaded.json()) as { size_bytes?: number }).size_bytes,
    'the stored object must be the size of the file that was sent',
  ).toBe(content.length);

  // Read the LISTING back. An upload that answered 201 and stored nothing
  // would make every assertion afterwards a statement about an empty bucket,
  // and "the agent could not read the file" would look like the size contract
  // failing rather than like the file never being there.
  const listed = await page.request.get(`${API}/artifacts/objects/${projectId}/${bucketName}`);
  expect(listed.status(), 'the bucket listing must be readable').toBe(200);
  expect(
    await listed.text(),
    'the uploaded file must appear in the bucket listing',
  ).toContain(fileName);
}

/** Send one prompt through the composer and require the start to be ADMITTED. */
async function sendTurn(page: Page, prompt: string): Promise<void> {
  const send = await fillComposer(page, prompt);
  const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', {
    timeout: 60_000,
  });
  await send.click();
  const response = await started;
  expect(response.status(), `the turn was refused: ${(await response.text()).slice(0, 300)}`).toBe(200);
}

/**
 * The newest stored assistant reply, once the mock's END sentinel has arrived.
 *
 * Used by the OVER-CAP case alone. The refusal it waits for is a few hundred
 * characters, so that reply settles in seconds; the under-cap case cannot use
 * this at all — see the comment in that test for what an 80,000-character
 * verbatim echo does to a settle, and what it asserts instead.
 */
async function settledAnswer(page: Page, projectId: string, conversationId: string): Promise<string> {
  await expectStoredAssistantAnswer(page, projectId, conversationId, {
    timeout: 180_000,
    message:
      'the read_file turn never produced a reply quoting a tool result — the artifact toolkit was ' +
      'skipped at assembly and the call was never dispatched',
    contains: MOCK_CALL_TOOL_SENTINEL,
  });
  return (
    (await readStoredTranscript(page, projectId, conversationId))
      .filter((row) => row.role === 'assistant')
      .at(-1)?.content ?? ''
  );
}

/**
 * The LIVE tool result's full text, read via ToolModal's `Copy OUTPUT` action.
 *
 * Calm `v3` activity rows omit completed body previews inline (`ActionView`),
 * and CodeMirror virtualizes lines inside the open modal, so copying the
 * modal's OUTPUT pane measures the full chunk-reassembled payload held by the
 * live client without forcing an 80k-character dump into closed timeline rows.
 */
async function liveToolPinText(page: Page, toolName: string, minimumLength: number): Promise<string> {
  const summaries = page.getByTestId('chat-answer-thought-accordion').getByRole('button', { name: /(Worked|Thought) for/ });
  await expect(
    summaries.last(),
    'the turn ran a tool but rendered no thinking panel to hold its row',
  ).toBeVisible({ timeout: 60_000 });
  await page.evaluate(() => {
    const target = window as unknown as { __eliteaCopiedToolOutput?: string };
    target.__eliteaCopiedToolOutput = '';
    Object.defineProperty(Navigator.prototype, 'clipboard', {
      configurable: true,
      get: () => ({
        writeText: (value: string) => {
          target.__eliteaCopiedToolOutput = value;
          return Promise.resolve();
        },
      }),
    });
  });
  const pin = page
    .locator(`[data-testid="chat-tool-action"][data-tool-action-name="${toolName}"]`)
    .first();
  const outputPane = page.getByTestId('tool-modal-pane-output');
  let text = '';
  await expect
    .poll(
      async () => {
        const modalOpen = await outputPane.isVisible().catch(() => false);
        if (!modalOpen) {
          for (const summary of await summaries.all()) {
            try {
              if ((await summary.getAttribute('aria-expanded')) !== 'true') {
                await summary.click({ timeout: 5_000 });
              }
            } catch {
              // A re-render between the read and the click detaches the node; the
              // next tick addresses its replacement.
            }
          }
          if ((await pin.count()) === 0) return 0;
          const toggle = pin.locator('button[aria-expanded]').first();
          if ((await toggle.getAttribute('aria-expanded')) !== 'true') {
            await toggle.click({ timeout: 5_000 }).catch(() => undefined);
          }
          await pin
            .getByTestId('chat-tool-action-view-details')
            .click({ timeout: 5_000 })
            .catch(() => undefined);
          return 0;
        }
        await outputPane.getByRole('button', { name: 'Copy OUTPUT' }).click({ timeout: 5_000 }).catch(() => undefined);
        text = await page.evaluate(
          () => (window as unknown as { __eliteaCopiedToolOutput?: string }).__eliteaCopiedToolOutput ?? '',
        );
        return text.length;
      },
      {
        timeout: 90_000,
        // Polled to the FULL length, not to "not empty": a chunked output
        // grows as its slices arrive, so a poll that settled on the first
        // chunk would make the length assertion below a race rather than a
        // measurement.
        message:
          `the ${toolName} tool modal never carried its whole output in the live transcript ` +
          `(wanted at least ${String(minimumLength)} characters)`,
      },
    )
    .toBeGreaterThanOrEqual(minimumLength);
  await page
    .getByRole('dialog')
    .getByRole('button', { name: 'Close' })
    .click({ timeout: 5_000 })
    .catch(() => page.keyboard.press('Escape'));
  await expect(outputPane).not.toBeVisible({ timeout: 5_000 }).catch(() => undefined);
  return text;
}

/* onetest: ELITEA-0362, ELITEA-0354, ELITEA-0350, ELITEA-0355 — a file between 60k and 200k
 * characters, uploaded through the Artifacts API, is read back IN FULL by an agent using the
 * Artifact toolkit: no size-limit error, and the content the file actually holds. */
test('an agent reads an 80k-character artifact back in full', async ({ page }) => {
  test.setTimeout(420_000);

  let fixture: ArtifactAgentFixture | undefined;
  try {
    fixture = await setUpArtifactAgent(page, 'medium');
    const token = `AUTOTESTMED${String(Date.now() % 1_000_000)}`;
    const fileName = `${AUTOTEST_PREFIX}medium_file.txt`;
    // ~80k: comfortably over the OLD 60k limit the case is about and well
    // under the 200k agent-path cap, so this file distinguishes the two.
    const content = filler(80_000, token);
    await uploadArtifact(page, fixture.projectId, fixture.bucketName, fileName, content);

    // SCRIPTED with the SDK's own argument shape. A model deciding to call
    // `read_file` is not what this case is about, and the mock decides nothing.
    await sendTurn(
      page,
      callToolWithArgumentsPrompt('read_file', { filename: fileName }, `read the full content of ${fileName}`),
    );

    // ASSERTED ON THE LIVE TRANSCRIPT, NOT ON THE STORED ROW. Measured twice
    // with the whole read delivered: the mock quotes a tool
    // result VERBATIM (`deploy/mock-llm/server.py`, "Resume: quote the tool
    // results verbatim") and this lane streams with a per-chunk delay, so an
    // 80,000-character result becomes an 80,000-character reply arriving at a
    // few characters a second — the stored row was still growing minutes after
    // a three-minute settle gave up, and the transcript API answers EMPTY for a
    // row that is still streaming. Waiting for that row to settle is waiting
    // for something this lane cannot deliver, and it says nothing about the
    // read: the claim is that the file's content reached the model, which the
    // live answer and the tool pin below both show while the turn is still
    // going.
    const answer = page.getByTestId('chat-message-list').getByTestId('application-answer').first();
    await expect(
      answer,
      'the reply must quote the file’s real content, not a summary of it or an empty result',
    ).toContainText(token, { timeout: 120_000 });
    await expect(
      answer,
      'a file under the 200k agent-path cap must not be refused for its size — the old 60k limit is gone',
    ).not.toContainText(SIZE_LIMIT_MARK);

    // THE LIVE PIN, BEFORE ANY RELOAD (#956). The result is far past one output
    // frame, so it reaches the browser as a sequence of
    // `agent_tool_output_chunk` events that the stream reducer reassembles
    // (`features/chat-messages/lib/chatStreamToolOutputChunks.ts`). Asserting
    // the STORED trace alone would pass on a browser that showed nothing and
    // only filled in after a refresh — which is precisely the half this test
    // exists to hold.
    const pinText = await liveToolPinText(page, 'read_file', content.length);
    expect(
      pinText,
      'the live tool row must hold the whole 80k result, not the prefix one frame could carry',
    ).toContain(token);
    expect(
      pinText.length,
      'the live tool row is shorter than the file, so the chunks were not reassembled in the browser',
    ).toBeGreaterThanOrEqual(content.length);
    // …and it must not be flagged partial: a hole or a digest mismatch would
    // mean the row is a prefix that merely looks complete.
    await expect(
      page.getByTestId('chat-tool-action-partial-output'),
      'the reassembled output was reported partial',
    ).toHaveCount(0);

    // STOP THE TURN once the proof is in. The mock is still re-streaming the
    // 80,000-character result at this point and will go on doing so for the
    // better part of an hour; measured, two such leftovers saturated the
    // worker and made the NEXT test in this very file time out on a reply that
    // normally settles in twenty seconds. Stopping is a product action (the
    // composer's own control, which DELETEs the task), so it also leaves the
    // lane as a user would.
    const stopButton = page.getByRole('button', { name: 'Stop generating' });
    if (await stopButton.count()) {
      await stopButton.first().click({ timeout: 10_000 }).catch(() => undefined);
    }
  } finally {
    await fixture?.dispose();
  }
});

/* onetest: ELITEA-0364 — a file OVER 200k characters read through the agent path comes back as the
 * size-limit error string, not as content: the cap is enforced on that path. */
test('an agent reading a 300k-character artifact gets the size-limit error', async ({ page }) => {
  test.setTimeout(420_000);

  let fixture: ArtifactAgentFixture | undefined;
  try {
    fixture = await setUpArtifactAgent(page, 'xlarge');
    const token = `AUTOTESTXL${String(Date.now() % 1_000_000)}`;
    const fileName = `${AUTOTEST_PREFIX}xlarge_file.txt`;
    const content = filler(300_000, token);
    await uploadArtifact(page, fixture.projectId, fixture.bucketName, fileName, content);

    await sendTurn(
      page,
      callToolWithArgumentsPrompt('read_file', { filename: fileName }, `read the full content of ${fileName}`),
    );

    const answer = await settledAnswer(page, fixture.projectId, fixture.conversationId);
    expect(
      answer,
      'a file over the 200k agent-path cap must come back as the size-limit refusal, so a caller can ' +
        'tell a refused read from a short file',
    ).toMatch(SIZE_LIMIT_MARK);
    expect(
      answer,
      'the refusal must NAME the cap it enforced — a refusal that does not say the limit leaves a ' +
        'caller unable to choose a slice that would fit',
    ).toContain(SIZE_LIMIT_CHARS);
    // AND NOT the content. A cap that reported itself and returned the file
    // anyway would satisfy the assertion above on its own, and the whole point
    // of the cap is that the payload does not reach the model.
    expect(
      answer.length,
      'the refused read returned the file as well as the error — the cap did not actually cap anything',
    ).toBeLessThan(200_000);
  } finally {
    await fixture?.dispose();
  }
});
