/**
 * The desktop build reports its webview's errors under the DESKTOP policy,
 * never the web one (ADR-0058 E9.3, issue 2460; host side E9.4a, issue 2461).
 * At the desktop default (`default_off`, the host fake answers `off`) an error
 * sends nothing; after the person opted in (`&telemetry=errors`) it sends one.
 * Both an uncaught error and a render error through the route's error screen
 * (`__harness.crash('route')`, `RouteError`) are covered (issue 3660).
 *
 * The network boundary is the harness's API stub, not the page's network log:
 * the harness replaces `window.fetch`, so a report never becomes a browser
 * request. Every request the page makes goes through that stub, and its record
 * (`window.__harness.telemetry.sent`) holds each report the route received.
 * A test that asserts zero first proves, in the same page, that the errors
 * were handled: it turns reports on (`__harness.setTelemetryLevel('errors')`,
 * the change Settings › Privacy makes), raises one more error and waits for
 * exactly that one in the same record.
 */
import { expect, test, type Page } from '@playwright/test';

// A cold Vite server compiles the whole shell on the first load.
test.setTimeout(180_000);

interface Recorded {
  webviewErrors: unknown[];
  sent: Record<string, unknown>[];
}

interface Harness {
  telemetry: Recorded;
  setTelemetryLevel: (level: 'off' | 'errors') => Promise<void>;
  crash: (at: string) => void;
}

const recorded = (page: Page) => page.evaluate(() => (window as unknown as { __harness: Harness }).__harness.telemetry);

async function open(page: Page, query: string): Promise<void> {
  await page.goto(`/?harness${query}`);
  await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible({ timeout: 150_000 });
}

async function throwTwo(page: Page, marker: string): Promise<void> {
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
  await settle(page);
}

/** Let the 0 ms timers and effects of the errors just raised run before the next step changes the level. */
async function settle(page: Page): Promise<void> {
  await page.evaluate(() => new Promise((resolve) => setTimeout(resolve, 50)));
}

/** A render error inside a route: the route's error screen catches and reports it. */
async function crashRoute(page: Page): Promise<void> {
  await page.evaluate(() => (window as unknown as { __harness: Harness }).__harness.crash('route'));
  await expect(page.getByRole('alert').first()).toContainText('the harness route failed to render');
  // RouteError reports from an effect: let it run before the next step changes the level.
  await settle(page);
}

/**
 * The positive control in the page under test: turn reports on as the person
 * would, raise one more error and wait for it. The errors raised before it
 * were handled by then, so `before` is what they sent.
 */
async function controlSendsOne(page: Page, before: number): Promise<void> {
  await page.evaluate(() => (window as unknown as { __harness: Harness }).__harness.setTelemetryLevel('errors'));
  await page.evaluate(() => {
    setTimeout(() => {
      throw new EvalError('the control error');
    }, 0);
  });
  await expect.poll(async () => (await recorded(page)).sent.length, { timeout: 15_000 }).toBe(before + 1);
  expect((await recorded(page)).sent.at(-1)?.['error_class']).toBe('EvalError');
}

test('at the desktop default the error sends nothing', async ({ page }) => {
  await open(page, '');
  await throwTwo(page, 'marker-off');
  await controlSendsOne(page, 0);
  // Only the control was sent: the two errors at the default sent nothing.
  const { sent, webviewErrors } = await recorded(page);
  expect(sent.map((report) => report['error_class'])).toEqual(['EvalError']);
  expect(JSON.stringify(sent)).not.toContain('marker-off');
  expect(webviewErrors).toHaveLength(1);
});

test('after the person opted in the error sends one scrubbed report', async ({ page }) => {
  await open(page, '&telemetry=errors');
  await throwTwo(page, 'marker-on');
  await expect.poll(async () => (await recorded(page)).sent.length, { timeout: 15_000 }).toBe(2);
  const { sent, webviewErrors } = await recorded(page);
  const first = sent[0] ?? {};
  expect(first['error_class']).toBe('TypeError');
  expect(first['platform']).toBe('macos');
  expect(JSON.stringify(sent)).not.toContain('marker-on');
  // The host keeps the latest scrubbed report; it does not upload it again.
  expect(webviewErrors).toHaveLength(2);
});

test('a render error at the desktop default sends nothing', async ({ page }) => {
  await open(page, '');
  await crashRoute(page);
  await controlSendsOne(page, 0);
  // Only the control was sent: the route's render error at the default sent nothing.
  expect((await recorded(page)).sent.map((report) => report['error_class'])).toEqual(['EvalError']);
});

test('after the person opted in a render error sends exactly one report', async ({ page }) => {
  await open(page, '&telemetry=errors');
  await crashRoute(page);
  await expect.poll(async () => (await recorded(page)).sent.length, { timeout: 15_000 }).toBe(1);
  // Exactly one: a re-render of the error screen is not a second report. The
  // control error after it is recorded second, so nothing else was pending.
  await controlSendsOne(page, 1);
  const { sent } = await recorded(page);
  expect(sent.map((report) => report['error_class'])).toEqual(['TypeError', 'EvalError']);
  expect(sent[0]?.['message']).toContain('the harness route failed to render');
});
