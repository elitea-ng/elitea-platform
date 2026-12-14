/**
 * "Send report" on the desktop (ADR-0058 E9.4b, issue 2699), on the harness
 * host fake for `telemetry_dump_preview` and `telemetry_send_dump`
 * (`window.__harness.telemetry`).
 *
 * With a crash dump on the device (`&dump`) the error screen shows "Send
 * report", both the app-wide one (`crash()`) and a route's (`crash('route')`); the dialog shows the report's text; Send posts that text, once, to
 * the report route, byte for byte the text shown. A send that fails can be
 * tried again (`&sendFails`), and the text is still posted once. Under the
 * policy `forbidden` the button is absent and the reason is shown. While the
 * preview is shown and Send is not pressed, nothing has reached the report
 * route (`rawSent`, the harness API stub's record: the harness replaces
 * `window.fetch`, so every request the page makes goes through it) and the
 * host was not asked to send; after Send the same record holds the text.
 */
import { expect, test, type Page } from '@playwright/test';

// A cold Vite server compiles the whole shell on the first load.
test.setTimeout(180_000);

interface Recorded {
  rawSent: string[];
  hostCalls: string[];
}

const recorded = (page: Page) =>
  page.evaluate(() => (window as unknown as { __harness: { telemetry: Recorded } }).__harness.telemetry);

/** `site` 'app': the app-wide boundary's screen; 'route': the route's (`RouteError`), where most render errors land. */
async function openAndCrash(page: Page, query: string, site: 'app' | 'route' = 'app'): Promise<void> {
  await page.goto(`/?harness${query}`);
  await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible({ timeout: 150_000 });
  await page.evaluate((at) => (window as unknown as { __harness: { crash: (at: string) => void } }).__harness.crash(at), site);
  await expect(page.getByRole('alert').first()).toContainText(site === 'app' ? 'Something went wrong' : 'the harness route failed to render');
}

/** Before Send: nothing reached the report route and the host was not asked to send. */
async function expectNothingSent(page: Page): Promise<void> {
  const { rawSent, hostCalls } = await recorded(page);
  expect(rawSent).toEqual([]);
  expect(hostCalls).not.toContain('telemetry_send_dump');
}

test('with a dump, the error screen sends exactly the previewed text, once', async ({ page }) => {
  await openAndCrash(page, '&dump');
  await page.getByTestId('error-boundary-send-report').click();

  const preview = page.getByTestId('send-report-preview');
  await expect(preview).toBeVisible();
  await expect(page.getByTestId('send-report-destination')).toContainText('Nothing else is sent');
  const shown = await preview.evaluate((element) => element.textContent ?? '');
  expect(shown).toContain('"error_class": "panic"');
  await expectNothingSent(page);

  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByTestId('send-report-sent')).toBeVisible();
  const { rawSent, hostCalls } = await recorded(page);
  expect(rawSent).toHaveLength(1);
  expect(rawSent[0]).toBe(shown);
  expect(hostCalls.filter((command) => command === 'telemetry_send_dump')).toHaveLength(1);
});

test('a send that fails can be tried again: the same text, posted once', async ({ page }) => {
  await openAndCrash(page, '&dump&sendFails');
  await page.getByTestId('error-boundary-send-report').click();
  const preview = page.getByTestId('send-report-preview');
  await expect(preview).toBeVisible();
  const shown = await preview.evaluate((element) => element.textContent ?? '');

  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByTestId('send-report-error')).toContainText('503');
  // The preview stays the one shown; the host still holds it under the same id.
  expect(await preview.evaluate((element) => element.textContent ?? '')).toBe(shown);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByTestId('send-report-sent')).toBeVisible();
  const { rawSent, hostCalls } = await recorded(page);
  expect(rawSent).toEqual([shown]);
  // The buttons only asked whether there is a report; the dialog previewed once.
  expect(hostCalls.filter((command) => command === 'telemetry_send_dump')).toHaveLength(2);
});

test('a crash inside a route: its error screen sends the previewed text, once', async ({ page }) => {
  await openAndCrash(page, '&dump', 'route');
  await page.getByTestId('error-boundary-send-report').click();

  const preview = page.getByTestId('send-report-preview');
  await expect(preview).toBeVisible();
  const shown = await preview.evaluate((element) => element.textContent ?? '');
  await expectNothingSent(page);
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await expect(page.getByTestId('send-report-sent')).toBeVisible();
  const { rawSent, hostCalls } = await recorded(page);
  expect(rawSent).toEqual([shown]);
  expect(hostCalls.filter((command) => command === 'telemetry_send_dump')).toHaveLength(1);
});

test('under forbidden the route error screen shows the reason, not the button', async ({ page }) => {
  await openAndCrash(page, '&dump&telemetryPolicy=forbidden', 'route');
  await expect(page.getByTestId('error-boundary-send-report-forbidden')).toBeVisible();
  await expect(page.getByTestId('error-boundary-send-report')).toHaveCount(0);
});

test('under forbidden the button is absent and the reason is shown', async ({ page }) => {
  await openAndCrash(page, '&dump&telemetryPolicy=forbidden');
  await expect(page.getByTestId('error-boundary-send-report-forbidden')).toBeVisible();
  await expect(page.getByTestId('error-boundary-send-report')).toHaveCount(0);
  expect((await recorded(page)).hostCalls).not.toContain('telemetry_send_dump');
});
