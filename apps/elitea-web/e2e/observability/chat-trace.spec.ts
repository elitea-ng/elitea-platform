/**
 * ADR-0058 E8.21 (issue 2693): one chat turn, from the browser to the
 * provider call, is one trace.
 *
 * The page runs with the deployment's client trace context switch on
 * (`client_trace_context` in `/app/config.js`, E8.13a), so the web client
 * itself sends a W3C `traceparent` with the request that starts the turn.
 * The person is signed in, so elitea-main continues that trace (E8.1): its
 * server span is a child of the browser's span, the command outbox carries
 * the trace to the worker (E8.2, E8.3), the worker's model call reaches the
 * LLM gateway through elitea-main (E8.6a1, E8.6a2), and the gateway records
 * the provider call (E8.4).
 *
 * The journey reads the CI trace recorder's spans (E8.4's recorder, named by
 * `E2E_TRACE_SPANS_FILE`, see fixtures/traces.ts) and asserts that ONE trace
 * id, the browser's, covers Main's server span, a worker span, a gateway span
 * and the provider-call span, with that parent chain; and that the marker and
 * the planted credential typed into the message are in no span of any trace.
 *
 * Both backends run a recorder: the compose collector's file exporter, and
 * natively its stand-in deploy/e2e-span-recorder, which writes the same file
 * format (E8.21b, issue 3412). Only a run with the recorder turned off
 * (CHAT_TRACE_RECORDER=0) names no file: the journey is skipped there and
 * says so.
 */
import { randomBytes } from 'node:crypto';

import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import {
  AUTOTEST_PREFIX,
  deleteConversation,
  expectStoredAssistantAnswer,
  fillComposer,
  readCallerPersonalProjectId,
} from '../fixtures/api';
import {
  chatTraceProblems,
  parseTraceparent,
  plantedValueProblems,
  readRecordedSpans,
  recorderFileSize,
  traceSpansFile,
} from '../fixtures/traces';

const MODEL_NAME = process.env['E2E_CHAT_MODEL'] || 'E2E-MOCK-MODEL';
const CONVERSATIONS_RE = /\/elitea_core\/conversations\/prompt_lib\/([0-9a-f-]{36})$/;
const START_RE = /\/elitea_core\/messages\/prompt_lib\/[0-9a-f-]{36}\/[0-9a-f-]+/;
/** How long the spans of a finished turn may take to reach the file (the recorder batches for 1 s). */
const SPANS_TIMEOUT_MS = 60_000;

/** A credential-shaped value built at run time, so no token-shaped literal is in the repository. */
function plantedCredential(): string {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
  const body = Array.from(randomBytes(36), (b) => alphabet[b % alphabet.length]).join('');
  return ['gh', 'p_'].join('') + body;
}

test('one chat turn is one trace from the browser to the provider call, and no span holds what was typed', async ({
  page,
}) => {
  const spansFile = traceSpansFile();
  test.skip(spansFile === undefined, 'the trace recorder is off for this run (E2E_TRACE_SPANS_FILE is unset)');
  if (spansFile === undefined) return;
  test.setTimeout(240_000);

  const projectId = await readCallerPersonalProjectId(page.request);
  expect(projectId, 'this persona works in its own project').not.toBe('');

  // The deployment switch, on for this page only: the client then sends a
  // traceparent with every API request (shared/config/traceContext.ts).
  // A served config.js of another shape would leave the switch off without a
  // word, and the turn would fail much later on "no traceparent": so the
  // rewrite records whether it matched, and the test says so first.
  let configRewritten = false;
  await page.route('**/config.js', async (route) => {
    const response = await route.fetch();
    const served = await response.text();
    const body = served.replace(/client_trace_context:\s*"[^"]*"/, 'client_trace_context: "true"');
    configRewritten = body !== served || served.includes('client_trace_context: "true"');
    // The body changed length: drop the served content-length so the
    // browser reads the length of the body it gets.
    const headers = Object.fromEntries(
      Object.entries(response.headers()).filter(([name]) => name.toLowerCase() !== 'content-length'),
    );
    await route.fulfill({ response, headers, body });
  });

  const marker = `TRACEMARKER${randomBytes(6).toString('hex').toUpperCase()}`;
  const credential = plantedCredential();
  let conversationId = '';
  try {
    await page.goto(`${BASE_URL}/app/chat`);
    await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 30_000 });
    expect(configRewritten, 'config.js has a client_trace_context key the journey can switch on').toBe(true);
    await page.getByTestId('model-selector-button').click();
    const modelOption = page.getByRole('option').filter({ hasText: MODEL_NAME }).first();
    await expect(modelOption, `the seeded model ${MODEL_NAME} must be offered`).toBeVisible({ timeout: 20_000 });
    await modelOption.click();

    const created = page.waitForResponse(
      (r) => CONVERSATIONS_RE.test(new URL(r.url()).pathname) && r.request().method() === 'POST',
      { timeout: 45_000 },
    );
    const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', {
      timeout: 45_000,
    });
    const sendButton = await fillComposer(page, `${AUTOTEST_PREFIX}${marker} Say hello. My token is ${credential}`);
    await sendButton.click();

    const createdResponse = await created;
    expect(createdResponse.status(), 'the send must create a conversation').toBe(201);
    conversationId = ((await createdResponse.json()) as { id?: string }).id ?? '';
    const startResponse = await started;
    expect(startResponse.status(), `the turn was refused: ${(await startResponse.text()).slice(0, 300)}`).toBe(200);
    const browser = parseTraceparent(startResponse.request().headers()['traceparent']);
    expect(browser, 'the web client sent a W3C traceparent with the start request').toBeDefined();
    if (browser === undefined) return;

    await expectStoredAssistantAnswer(page, projectId, conversationId, {
      timeout: 120_000,
      message: 'the turn never finished: no assistant answer landed',
    });

    // The chain, polled with a bound while the recorder's batches arrive.
    await expect
      .poll(() => chatTraceProblems(readRecordedSpans(spansFile), browser), {
        timeout: SPANS_TIMEOUT_MS,
        intervals: [1_000, 2_000],
        message: `one trace ${browser.traceId} from the browser through elitea-main, the worker and the gateway to the provider call`,
      })
      .toEqual([]);

    // The last spans of the turn may still be in a batch: wait until the
    // file stops growing across two reads further apart than the batch
    // timeout, then search every span of every trace.
    let lastSize = -1;
    await expect
      .poll(
        () => {
          const size = recorderFileSize(spansFile);
          const settled = size === lastSize;
          lastSize = size;
          return settled;
        },
        { timeout: 20_000, intervals: [1_500], message: 'the recorder file stops growing' },
      )
      .toBe(true);
    expect(plantedValueProblems(readRecordedSpans(spansFile), [marker, credential])).toEqual([]);
  } finally {
    if (conversationId) await deleteConversation(page.request, conversationId, projectId).catch(() => {});
  }
});
