/**
 * The web application reports its own errors (ADR-0058 E9.3, issue 2460).
 *
 * The web policy is made `default_on` at `errors` by rewriting the platform
 * settings answer; the report route is intercepted and answered 202, so the
 * test reads exactly what the page sent. An uncaught error carrying a URL
 * with a query and a token-like value is thrown in the page: one report
 * arrives, scrubbed. A repeat of the same error inside a minute sends none.
 *
 * The render case: a real conversation is opened with its message list
 * served by the test, the answer's `message_items` an object instead of a
 * list. The page's row adapter passes `message_items` through as served (it
 * coerces only `content`, so a non-text `content` never throws), and turning
 * the rows into the chat history spreads them while React renders the chat
 * box: a TypeError in every engine. The error screen (the route's error
 * component or the app-wide boundary, both report) catches it, and one report
 * arrives that holds neither the conversation's text nor its id.
 */
import { test, expect, type Page, type Request } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { AUTOTEST_PREFIX, createConversation, deleteConversation } from '../fixtures/api';
import { chatIds, chatPath } from '../fixtures/chatAddress';

const MARKER_QUERY = 'marker-query-2460';

const CONVERSATION_TEXT = 'conversation-text-marker-2460';

/** The body of one recorded report, as an object; fails the test when there is none. */
function bodyOf(request: Request | undefined): Record<string, unknown> {
  if (request === undefined) throw new Error('no report was recorded');
  return request.postDataJSON() as Record<string, unknown>;
}

/** The web policy made `default_on` at `errors`, and every report recorded and answered 202. */
async function interceptReports(page: Page): Promise<Request[]> {
  await page.route('**/elitea_core/platform_settings/prompt_lib*', async (route) => {
    const response = await route.fetch();
    const body = (await response.json()) as Record<string, unknown>;
    await route.fulfill({ response, json: { ...body, client_telemetry: { policy: 'default_on', level: 'errors' } } });
  });
  const reports: Request[] = [];
  await page.route('**/api/v2/telemetry/client', async (route) => {
    reports.push(route.request());
    await route.fulfill({ status: 202, json: { accepted: true } });
  });
  return reports;
}

test.describe('a render error', () => {
  let conversationId = '';

  test.beforeEach(async ({ request }) => {
    conversationId = await createConversation(request, `${AUTOTEST_PREFIX}client-telemetry-${Date.now()}`);
  });

  test.afterEach(async ({ request }) => {
    if (conversationId !== '') await deleteConversation(request, conversationId);
  });

  test('reaches the report route once, with no conversation text', async ({ page }) => {
    const reports = await interceptReports(page);
    const chat = await chatIds(page.request, conversationId);
    await page.route(chatPath(chat, 'messages'), (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          items: [
            { id: '9201', uid: '00000000-0000-4000-8000-000000002460', role: 'user', content: CONVERSATION_TEXT, conversation_id: conversationId, created_at: '2026-12-07T10:00:00Z' },
            // Not a list: spreading it into the chat history throws while React renders.
            { id: '9202', uid: '00000000-0000-4000-8000-000000002461', role: 'assistant', content: CONVERSATION_TEXT, message_items: { text: CONVERSATION_TEXT }, conversation_id: conversationId, created_at: '2026-12-07T10:00:01Z', metadata: {} },
          ],
          total: 2,
          page: 0,
          page_size: 50,
          total_pages: 1,
        }),
      }),
    );
    await page.route(/\/elitea_core\/message_traces\/prompt_lib\//, (route) =>
      route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ rows: [], total: 0 }) }),
    );

    await page.goto(`${BASE_URL}/app/chat/${conversationId}`);
    await expect(page.getByRole('alert').first()).toBeVisible({ timeout: 30_000 });
    await expect.poll(() => reports.length, { timeout: 15_000 }).toBe(1);

    const sent = bodyOf(reports[0]);
    const raw = JSON.stringify(sent);
    expect(raw).not.toContain(CONVERSATION_TEXT);
    // The number is short, so look for it where a leak would put it: in a path. The address holds the GUID.
    expect(raw).not.toContain(`/${chat.number}`);
    expect(raw).not.toContain(chat.guid);
    expect(sent['platform']).toBe('web');
    expect(String(sent['route'] ?? '')).not.toContain('?');
  });
});

test('an uncaught error becomes one scrubbed report', async ({ page }) => {
  const reports = await interceptReports(page);

  const settingsRead = page.waitForResponse('**/elitea_core/platform_settings/prompt_lib*');
  await page.goto(`${BASE_URL}/`);
  await settingsRead;

  const throwInPage = () =>
    page.evaluate((marker) => {
      setTimeout(() => {
        throw new TypeError(`load failed https://api.example.com/x?${marker}=1 in /Users/alice/app.ts`);
      }, 0);
    }, MARKER_QUERY);

  await expect(async () => {
    await throwInPage();
    expect(reports.length).toBeGreaterThan(0);
  }).toPass({ timeout: 15_000 });

  const sent = bodyOf(reports[0]);
  expect(sent['error_class']).toBe('TypeError');
  expect(sent['platform']).toBe('web');
  const raw = JSON.stringify(sent);
  expect(raw).not.toContain(MARKER_QUERY);
  expect(raw).not.toContain('alice');
  expect(String(sent['route'] ?? '/')).not.toContain('?');

  // The same error again inside the minute is de-duplicated: after it, a
  // different error is the only new report.
  const before = reports.length;
  await throwInPage();
  await page.evaluate(() => {
    setTimeout(() => {
      throw new RangeError('a different error');
    }, 0);
  });
  await expect.poll(() => reports.length, { timeout: 15_000 }).toBe(before + 1);
  expect(bodyOf(reports.at(-1))['error_class']).toBe('RangeError');
});

/*
 * Settings › Privacy (ADR-0058 E9.6, issue 2463): at the web default
 * (`default_on`, `errors`) the control shows `errors`; turning it off stops
 * the reports at once, with no reload. A second, different error after the
 * first proves the first was handled (and not merely late).
 */
test('the privacy control shows errors at the default, and off stops the reports', async ({ page }) => {
  const reports = await interceptReports(page);

  const settingsRead = page.waitForResponse('**/elitea_core/platform_settings/prompt_lib*');
  await page.goto(`${BASE_URL}/app/settings/privacy`);
  await settingsRead;

  const errors = page.getByRole('radio', { name: 'Errors', exact: true });
  await expect(errors).toBeChecked({ timeout: 30_000 });
  await page.getByRole('radio', { name: 'Off', exact: true }).check();
  await expect(page.getByRole('radio', { name: 'Off', exact: true })).toBeChecked();
  await expect.poll(() => page.evaluate(() => window.localStorage.getItem('el.telemetry.level'))).toBe('off');

  await page.evaluate((marker) => {
    setTimeout(() => {
      throw new TypeError(`after off ${marker}`);
    }, 0);
    setTimeout(() => {
      throw new RangeError(`after off, second ${marker}`);
    }, 0);
  }, MARKER_QUERY);
  // Both errors have reached the handlers once the page answers again.
  await page.evaluate(() => new Promise((resolve) => setTimeout(resolve, 50)));
  expect(reports).toHaveLength(0);
});
