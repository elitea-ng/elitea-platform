/**
 * The web application reports its own errors (ADR-0058 E9.3, issue 2460).
 *
 * The web policy is made `default_on` at `errors` by rewriting the platform
 * settings answer; the report route is intercepted and answered 202, so the
 * test reads exactly what the page sent. An uncaught error carrying a URL
 * with a query and a token-like value is thrown in the page: one report
 * arrives, scrubbed. A repeat of the same error inside a minute sends none.
 */
import { test, expect, type Request } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';

const MARKER_QUERY = 'marker-query-2460';

test('an uncaught error becomes one scrubbed report', async ({ page }) => {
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

  const sent = reports[0]?.postDataJSON() as Record<string, unknown>;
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
  expect((reports.at(-1)?.postDataJSON() as Record<string, unknown>)['error_class']).toBe('RangeError');
});
