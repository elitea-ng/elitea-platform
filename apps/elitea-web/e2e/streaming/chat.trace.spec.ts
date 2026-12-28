/**
 * ADR-0058 E8.4 (issue 2437): one chat turn makes one trace.
 *
 * The journey sends one chat turn. The request that starts the turn carries
 * a W3C `traceparent` with a trace id this test chose, so the turn's spans in
 * elitea-main, the worker and the LLM gateway all belong to that trace. The
 * prompt carries a planted marker.
 *
 * This spec does not read the spans. It writes the trace id and the marker
 * to `playwright-results/chat-trace-handoff.json`. After Playwright exits,
 * apps/elitea-web/scripts/chat-stream-e2e.sh gives that file and the CI trace
 * recorder's output (deploy/docker-compose.trace-recorder.yml) to
 * scripts/ci/assert-chat-trace.mjs, which asserts the trace shape and that
 * no span holds the marker. The browser leg of the trace is E8.21 (#2693).
 */
import { randomBytes } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';

import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import {
  AUTOTEST_PREFIX,
  deleteConversation,
  expectStoredAssistantAnswer,
  fillComposer,
  readCallerPersonalProjectId,
} from '../fixtures/api';

const MODEL_NAME = process.env['E2E_CHAT_MODEL'] || 'E2E-MOCK-MODEL';
const CONVERSATIONS_RE = /\/elitea_core\/conversations\/prompt_lib\/([0-9a-f-]{36})$/;
const START_RE = /\/elitea_core\/messages\/prompt_lib\/[0-9a-f-]{36}\/[0-9a-f-]+/;

/** Where chat-stream-e2e.sh reads the handoff (relative to apps/elitea-web). */
const HANDOFF_FILE = path.join('playwright-results', 'chat-trace-handoff.json');

test('one chat turn sent with a traceparent makes one trace through main, the worker and the gateway', async ({
  page,
}) => {
  test.setTimeout(240_000);

  const projectId = await readCallerPersonalProjectId(page.request);
  expect(projectId, 'this persona works in its own project').not.toBe('');

  const traceId = randomBytes(16).toString('hex');
  const parentSpanId = randomBytes(8).toString('hex');
  const traceparent = `00-${traceId}-${parentSpanId}-01`;
  const marker = `TRACEMARKER${randomBytes(6).toString('hex').toUpperCase()}`;

  // The start request, and only it, carries the test's traceparent. The web
  // client's own trace context switch (VITE_CLIENT_TRACE_CONTEXT) is off on
  // this stack, so no other header competes with it.
  await page.route(START_RE, async (route) => {
    if (route.request().method() !== 'POST') return route.continue();
    return route.continue({ headers: { ...route.request().headers(), traceparent } });
  });

  let conversationId = '';
  try {
    await page.goto(`${BASE_URL}/app/chat`);
    await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 30_000 });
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
    const sendButton = await fillComposer(page, `${AUTOTEST_PREFIX}${marker} Say hello.`);
    await sendButton.click();

    const createdResponse = await created;
    expect(createdResponse.status(), 'the send must create a conversation').toBe(201);
    conversationId = ((await createdResponse.json()) as { id?: string }).id ?? '';
    const startResponse = await started;
    expect(startResponse.status(), `the turn was refused: ${(await startResponse.text()).slice(0, 300)}`).toBe(200);
    expect(startResponse.request().headers()['traceparent'], 'the start request carried the traceparent').toBe(
      traceparent,
    );

    await expectStoredAssistantAnswer(page, projectId, conversationId, {
      timeout: 120_000,
      message: 'the turn never finished: no assistant answer landed',
    });

    fs.mkdirSync(path.dirname(HANDOFF_FILE), { recursive: true });
    fs.writeFileSync(HANDOFF_FILE, `${JSON.stringify({ traceId, parentSpanId, markers: [marker] })}\n`);
  } finally {
    if (conversationId) await deleteConversation(page.request, conversationId, projectId).catch(() => {});
  }
});
