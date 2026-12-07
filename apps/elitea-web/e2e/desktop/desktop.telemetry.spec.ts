/**
 * The desktop build reports its webview's errors under the DESKTOP policy,
 * never the web one (ADR-0058 E9.3, issue 2460; host side E9.4a, issue 2461).
 * At the desktop default (`default_off`, the host fake answers `off`) the
 * same error sends nothing; after the person opted in (`&telemetry=errors`)
 * it sends one. Asserted on the page's network log and on the harness host
 * fake (`window.__harness.telemetry`).
 */
import { expect, test, type Page } from '@playwright/test';

// A cold Vite server compiles the whole shell on the first load.
test.setTimeout(180_000);

interface Recorded {
  webviewErrors: unknown[];
  sent: unknown[];
}

const recorded = (page: Page) =>
  page.evaluate(() => (window as unknown as { __harness: { telemetry: Recorded } }).__harness.telemetry);

async function openAndThrow(page: Page, query: string, marker: string): Promise<string[]> {
  const network: string[] = [];
  page.on('request', (request) => {
    if (request.url().includes('/telemetry/client')) network.push(request.url());
  });
  await page.goto(`/?harness${query}`);
  await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible({ timeout: 150_000 });
  await page.evaluate((m) => {
    setTimeout(() => {
      throw new TypeError(`render failed https://api.example.com/x?${m}=1`);
    }, 0);
  }, marker);
  // A second, different error: once it is recorded (or not), the first was handled.
  await page.evaluate(() => {
    setTimeout(() => {
      throw new RangeError('second');
    }, 0);
  });
  return network;
}

test('at the desktop default the error sends nothing', async ({ page }) => {
  const network = await openAndThrow(page, '', 'marker-off');
  // The level resolves before any error (the fake answers at once); give the handlers a turn.
  await expect.poll(async () => (await recorded(page)).sent.length, { timeout: 2_000 }).toBe(0);
  expect((await recorded(page)).webviewErrors).toHaveLength(0);
  expect(network).toHaveLength(0);
});

test('after the person opted in the error sends one scrubbed report', async ({ page }) => {
  await openAndThrow(page, '&telemetry=errors', 'marker-on');
  await expect.poll(async () => (await recorded(page)).sent.length, { timeout: 15_000 }).toBe(2);
  const { sent, webviewErrors } = await recorded(page);
  const first = sent[0] as Record<string, unknown>;
  expect(first['error_class']).toBe('TypeError');
  expect(first['platform']).toBe('macos');
  expect(JSON.stringify(sent)).not.toContain('marker-on');
  // The host keeps the latest scrubbed report; it does not upload it again.
  expect(webviewErrors).toHaveLength(2);
});
