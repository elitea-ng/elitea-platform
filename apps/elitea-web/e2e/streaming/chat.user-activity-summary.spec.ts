/**
 * The User activity drawer's summary counts a real model call (ADR-0058
 * E10.4b, issue 2707).
 *
 * The chat persona sends one message; the turn's model call is written to the
 * gateway request log under that person's id. An administrator then opens the
 * person's User activity drawer, whose audit rows hold nothing for a chat, and
 * the Activity summary must show at least one model call, linked to
 * Analytics › Users.
 *
 * It lives under `streaming/` because the `journeys/` stack has no model
 * backend: a model call cannot happen there. It runs on `chat-stream` (the
 * offline mock), serially with the other chat journeys.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../playwright.config';
import { fillComposer } from '../fixtures/api';

const CHAT_PERSONA = 'e2e-chat@autotest.local';
const START_RE = /\/elitea_core\/messages\/prompt_lib\/([0-9a-f-]{36})\/[0-9a-f-]+/;
const MODEL_NAME = process.env['E2E_CHAT_MODEL'] || 'E2E-MOCK-MODEL';

test('a chat turn shows up as a model call in the User activity summary', async ({ page, browser }) => {
  test.setTimeout(180_000);

  // ── As the chat persona: one message, one answer ──
  await page.goto(BASE_URL + '/app/chat');
  await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 30_000 });
  await page.getByTestId('model-selector-button').click();
  const modelOption = page.getByRole('option').filter({ hasText: MODEL_NAME }).first();
  await expect(modelOption, `the seeded model ${MODEL_NAME} must be offered`).toBeVisible({ timeout: 20_000 });
  await modelOption.click();
  await expect(page.getByTestId('model-selector-name')).toContainText(MODEL_NAME, { timeout: 10_000 });

  // fillComposer retries the fill until Send is enabled: a bare fill can be
  // discarded while the pane resolves its conversation.
  const sendButton = await fillComposer(page, `autotest activity ${Date.now()}`);
  const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', {
    timeout: 30_000,
  });
  await sendButton.click();
  expect((await started).status(), 'the turn must be admitted').toBeLessThan(300);
  const answer = page.getByTestId('chat-message-list').getByTestId('application-answer').first();
  await expect(answer, 'the turn must answer, which means the model was called').not.toHaveText('', {
    timeout: 90_000,
  });

  // ── As the administrator: the person's User activity drawer ──
  const admin = await browser.newContext({ storageState: STORAGE_STATE.admin });
  try {
    const adminPage = await admin.newPage();
    const listing = await adminPage.request.get(
      `${BASE_URL}/api/v2/admin/auth_users/administration?limit=100&offset=0&search=${CHAT_PERSONA}`,
    );
    expect(listing.status(), 'the user listing must answer').toBe(200);
    const listed = (await listing.json()) as { rows?: { id: number; email: string }[] };
    const personId = listed.rows?.find((entry) => entry.email === CHAT_PERSONA)?.id;
    expect(personId, `${CHAT_PERSONA} must be a listed user`).toBeGreaterThan(0);

    await adminPage.goto(BASE_URL + '/admin/app/users', { waitUntil: 'domcontentloaded' });
    await adminPage.getByTestId('admin-users-search').fill(CHAT_PERSONA);
    const row = adminPage.getByRole('row').filter({ hasText: CHAT_PERSONA });
    await expect(row).toHaveCount(1, { timeout: 20_000 });

    // The request log is written after the answer streams, so the drawer is
    // reopened until the call is in (the drawer reads on open).
    await expect(async () => {
      const summary = adminPage.waitForResponse((r) =>
        r.url().includes('/elitea_core/user_activity_summary/administration'),
      );
      await row.getByRole('button', { name: 'User activity' }).click();
      const response = await summary;
      expect(response.status(), 'the summary read must be authorised').toBe(200);
      expect(new URL(response.url()).searchParams.get('user_id')).toBe(String(personId));
      const body = (await response.json()) as { days?: { model_calls: number }[] };
      const calls = (body.days ?? []).reduce((sum, day) => sum + day.model_calls, 0);
      if (calls < 1) {
        await adminPage.keyboard.press('Escape');
      }
      expect(calls, 'the chat turn is at least one model call today').toBeGreaterThanOrEqual(1);
    }).toPass({ timeout: 60_000 });

    // One link per UTC day, named with the day and both counts, opening
    // Analytics › Users on this person over that day.
    const strip = adminPage.getByTestId('user-activity-summary');
    const dayLink = strip
      .getByRole('link', { name: /^\d{4}-\d{2}-\d{2}: [1-9]\d* model calls, \d+ runs that called a model$/ })
      .first();
    await expect(dayLink).toBeVisible({ timeout: 15_000 });
    const href = new URL(String(await dayLink.getAttribute('href')), BASE_URL);
    expect(href.pathname).toBe('/app/settings/analytics');
    expect(href.searchParams.get('user_id')).toBe(String(personId));
    expect(href.searchParams.get('date_from')).toMatch(/T00:00:00\.000Z$/);
  } finally {
    await admin.close();
  }
});
