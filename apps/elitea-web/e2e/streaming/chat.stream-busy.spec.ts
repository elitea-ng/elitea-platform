/**
 * The stream of a turn is refused with HTTP 429 (the server's own admission
 * gate: "too many active event streams", with `Retry-After`) and stays
 * refused for a while (ADR-0076 S7a, #4861).
 *
 * Before, a person watched a spinner: the transport reported the interrupted
 * connection to nobody. Now, after the short ladder of retries, the chat says
 * the connection was interrupted and offers Retry, the composer's Stop is
 * still the control of the open run, and Retry reopens the stream from the
 * last cursor as soon as the server lets it.
 *
 * The browser's `EventSource` cannot read the status or the headers of a
 * refused stream, so the 429 is told by the route here and the journey proves
 * what the person sees: the notice, a usable Stop, and the answer after Retry.
 *
 * The model is the mock's slow script (see `chat.stop.spec.ts`).
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { fillComposer } from '../fixtures/api';

const START_RE = /\/elitea_core\/messages\/prompt_lib\/([0-9a-f-]{36})\/[0-9a-f-]+/;
const EVENTS_RE = /\/executions\/([0-9a-f-]{36})\/[^/]+\/events/;

const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'E2E-MOCK-MODEL';
const SLOW_MARKER = '[[mock:slow]]';
const SLOW_SENTINEL = 'MOCKSTREAMEND';

test('a stream refused with 429 shows the lost-connection notice, keeps Stop usable, and Retry brings the answer', async ({ page }) => {
  // The short ladder is four waits of up to 1, 2, 4 and 8 s; the mock turn is about 20 s.
  test.setTimeout(240_000);

  let refuse = true;
  let refused = 0;
  await page.route(EVENTS_RE, async (route) => {
    if (!refuse) {
      await route.continue();
      return;
    }
    refused += 1;
    await route.fulfill({
      status: 429,
      headers: { 'retry-after': '2', 'content-type': 'text/plain' },
      body: 'too many active event streams',
    });
  });

  await page.goto(`${BASE_URL}/app/chat`);
  await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 30_000 });
  await page.getByTestId('model-selector-button').click();
  const option = page.getByRole('option').filter({ hasText: MOCK_MODEL }).first();
  await expect(option, `the mock model ${MOCK_MODEL} must be offered`).toBeVisible({ timeout: 20_000 });
  await option.click();
  await expect(page.getByTestId('model-selector-name')).toContainText(MOCK_MODEL, { timeout: 10_000 });

  const send = await fillComposer(page, `autotest stream-busy ${Date.now()} ${SLOW_MARKER}`);
  const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', { timeout: 30_000 });
  await send.click();
  expect((await started).status(), 'the turn must be admitted; only its stream is refused').toBe(200);

  // After the first refusal and the four retries of the short ladder, the chat says so.
  const notice = page.getByTestId('chat-stream-lost-notice');
  await expect(notice, 'a stream that stays refused must be shown, not left as a spinner').toBeVisible({ timeout: 90_000 });
  await expect(notice).toContainText('Connection interrupted');
  expect(refused, 'the first request and the four retries of the ladder were refused').toBeGreaterThanOrEqual(5);

  // The run is still open: Stop, not Send, is the composer's control.
  await expect(page.getByRole('button', { name: 'Stop generating' })).toBeEnabled();

  // The server lets the stream in again; Retry reopens it at once from the last cursor.
  refuse = false;
  await page.getByTestId('chat-stream-retry').click();
  await expect(page.getByText(SLOW_SENTINEL, { exact: false }).first(), 'the answer arrives after Retry').toBeVisible({ timeout: 90_000 });
  await expect(notice).toBeHidden({ timeout: 10_000 });
});
