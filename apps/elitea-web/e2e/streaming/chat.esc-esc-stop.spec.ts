/**
 * Esc Esc stops a running reply, as Stop does (issue 3555).
 *
 * The docs (`menus/chat.mdx`) say: "you can also press **Esc** twice quickly
 * anywhere on the page". On the demo stack both presses reached the window and
 * nothing stopped. The unit test of `useDoubleEscape` mounts the hook alone, so
 * it could not see what the chat page puts around it. This journey presses the
 * keys on the real page while a slow turn streams, once with focus in the
 * message box and once with focus on the page, and asserts the cancel request
 * reached the server (`DELETE /elitea_core/task/...`, 204) and the composer
 * was released.
 *
 * The model is pinned to the mock's `[[mock:slow]]` mode, as in
 * `chat.stop.spec.ts`: the turn has to stay open long enough to act during.
 */
import { expect, test, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { fillComposer, readStoredAssistantAnswer } from '../fixtures/api';

const CONVERSATIONS_RE = /\/elitea_core\/conversations\/prompt_lib\/([0-9a-f-]{36})$/;
const START_RE = /\/elitea_core\/messages\/prompt_lib\/([0-9a-f-]{36})\/[0-9a-f-]+/;
/** `DELETE /elitea_core/task/prompt_lib/{projectID}/{responseMessageID}`: the cancel. */
const CANCEL_RE = /\/elitea_core\/task\/prompt_lib\/([0-9a-f-]{36})\/([0-9a-f-]+)$/;
const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'E2E-MOCK-MODEL';
const SLOW_MARKER = '[[mock:slow]]';

/** A new chat with the mock model, a slow turn sent, and Stop on screen; answers the response message id. */
async function startSlowTurn(page: Page, label: string): Promise<string> {
  await page.goto(`${BASE_URL}/app/chat`);
  await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 30_000 });
  await page.getByTestId('model-selector-button').click();
  const modelOption = page.getByRole('option').filter({ hasText: MOCK_MODEL }).first();
  await expect(modelOption, `the mock model ${MOCK_MODEL} must be offered`).toBeVisible({ timeout: 20_000 });
  await modelOption.click();
  await expect(page.getByTestId('model-selector-name')).toContainText(MOCK_MODEL, { timeout: 10_000 });

  const sendButton = await fillComposer(page, `autotest esc esc ${label} ${Date.now()} ${SLOW_MARKER}`);
  const created = page.waitForResponse((r) => CONVERSATIONS_RE.test(new URL(r.url()).pathname) && r.request().method() === 'POST', { timeout: 30_000 });
  const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', { timeout: 30_000 });
  await sendButton.click();
  const createdResponse = await created;
  expect(createdResponse.status(), 'the send must create a real conversation').toBe(201);
  const projectId = CONVERSATIONS_RE.exec(new URL(createdResponse.url()).pathname)?.[1] ?? '';
  const conversationId = ((await createdResponse.json()) as { id?: string }).id ?? '';
  const startResponse = await started;
  expect(startResponse.status(), `the turn was refused: ${(await startResponse.text()).slice(0, 300)}`).toBe(200);
  const { response_message_id: responseId } = (await startResponse.json()) as { response_message_id?: string };
  expect(responseId, 'the start response must name the response message').toMatch(/^[0-9a-f-]{36}$/);

  // Mid-stream: part of the slow reply is stored (so the cancel keeps it) and Stop replaces Send.
  await expect
    .poll(async () => (await readStoredAssistantAnswer(page, projectId, conversationId)).content, {
      timeout: 60_000,
      message: 'the slow reply never reached slow-005 in the store; the mock did not honour the slow marker',
    })
    .toContain('slow-005');
  await expect(page.getByRole('button', { name: 'Stop generating' })).toBeVisible({ timeout: 30_000 });
  return responseId ?? '';
}

async function pressEscEscAndExpectStop(page: Page, responseId: string): Promise<void> {
  const cancelled = page.waitForResponse(
    (r) => r.request().method() === 'DELETE' && CANCEL_RE.exec(new URL(r.url()).pathname)?.[2] === responseId,
    { timeout: 30_000 },
  );
  // Within the 500 ms window (`DOUBLE_ESCAPE_MS`).
  await page.keyboard.press('Escape');
  await page.keyboard.press('Escape');
  const cancelResponse = await cancelled;
  expect(cancelResponse.status(), `the cancel was rejected: ${(await cancelResponse.text()).slice(0, 300)}`).toBe(204);
  await expect(page.getByRole('button', { name: 'Stop generating' }), 'the reply must stop, as with Stop').toBeHidden({ timeout: 60_000 });
  await expect(page.getByTestId('chat-message-input'), 'Esc Esc releases the composer').toBeEditable({ timeout: 60_000 });
}

test.describe('Esc Esc stops a running reply (issue 3555)', () => {
  test.setTimeout(240_000);

  test('with focus in the message box', async ({ page }) => {
    const responseId = await startSlowTurn(page, 'box');
    await page.getByTestId('chat-message-input').focus();
    await pressEscEscAndExpectStop(page, responseId);
  });

  test('with focus on empty page space', async ({ page }) => {
    const responseId = await startSlowTurn(page, 'page');
    // Away from every control: focus leaves the composer for the document.
    await page.evaluate(() => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    });
    await pressEscEscAndExpectStop(page, responseId);
  });
});
