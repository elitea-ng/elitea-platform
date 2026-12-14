/**
 * The desktop's consent to error reports (ADR-0058 E9.6, issue 2463), on the
 * harness host fake (`window.__harness.telemetry`).
 *
 * First run (`&firstRun`, the notice `App` shows after the first sign-in):
 * the notice names the destination and says the device signals are not
 * reports; Settings › Privacy shows `off`; an error then sends nothing, and
 * the host is not handed it either. After the person chooses `errors`, the
 * next error sends one report. After a reload the notice is not shown again.
 *
 * `sent` is the network boundary: the harness replaces `window.fetch`, so a
 * report never becomes a browser request, and its API stub records each one
 * the report route received. The report after the choice is the positive
 * control in the same record.
 */
import { expect, test, type Page } from '@playwright/test';

// A cold Vite server compiles the whole shell on the first load.
test.setTimeout(180_000);

interface Recorded {
  webviewErrors: unknown[];
  sent: unknown[];
  hostCalls: string[];
}

const recorded = (page: Page) =>
  page.evaluate(() => (window as unknown as { __harness: { telemetry: Recorded } }).__harness.telemetry);

/** Two different errors in a row: once the second is handled, so was the first. */
async function throwTwo(page: Page, marker: string): Promise<void> {
  await page.evaluate((m) => {
    setTimeout(() => {
      throw new TypeError(`consent ${m}`);
    }, 0);
    setTimeout(() => {
      throw new RangeError(`consent second ${m}`);
    }, 0);
  }, marker);
  await page.evaluate(() => new Promise((resolve) => setTimeout(resolve, 50)));
}

test('first run: the notice, off, nothing sent until the person turns reports on', async ({ page }) => {
  // The notice shows over the app, not over Settings: a modal makes the rest of the page inert.
  await page.goto('/?harness&firstRun');

  const notice = page.getByTestId('telemetry-first-run-notice');
  await expect(notice).toBeVisible({ timeout: 150_000 });
  await expect(notice).toContainText('your organization’s server');
  await expect(notice).toContainText('security event');
  await expect(page.getByTestId('telemetry-first-run-state')).toContainText('Error reports are off');
  // "Open Settings › Privacy" closes the notice and opens the control it names.
  await notice.getByRole('button', { name: 'Open Settings › Privacy' }).click();
  await expect(notice).toBeHidden();

  const off = page.getByRole('radio', { name: 'Off', exact: true });
  await expect(off).toBeChecked();

  await throwTwo(page, 'before-choice');
  const before = await recorded(page);
  expect(before.sent).toHaveLength(0);
  expect(before.webviewErrors).toHaveLength(0);
  expect(before.hostCalls).not.toContain('telemetry_webview_error');

  // `click`, not `check`: the control shows the host's answer, so it turns checked once `telemetry_set_level` returns.
  await page.getByRole('radio', { name: 'Errors', exact: true }).click();
  await expect.poll(async () => (await recorded(page)).hostCalls).toContain('telemetry_set_level');
  await expect(page.getByRole('radio', { name: 'Errors', exact: true })).toBeChecked();

  await page.evaluate(() => {
    setTimeout(() => {
      throw new TypeError('consent after-choice');
    }, 0);
  });
  await expect.poll(async () => (await recorded(page)).sent.length, { timeout: 15_000 }).toBe(1);
  expect((await recorded(page)).hostCalls).toContain('telemetry_webview_error');

  // Shown once: a new load of the page does not show the notice again.
  await page.goto('/?harness&firstRun&at=/settings/privacy');
  await expect(page.getByRole('radio', { name: 'Off', exact: true })).toBeVisible({ timeout: 150_000 });
  await expect(page.getByTestId('telemetry-first-run-notice')).toHaveCount(0);
});

for (const policy of ['required', 'forbidden'] as const) {
  test(`under ${policy} the control is hidden with the reason`, async ({ page }) => {
    await page.goto(`/?harness&at=/settings/privacy&telemetryPolicy=${policy}`);
    await expect(page.getByTestId('privacy-hidden-reason')).toBeVisible({ timeout: 150_000 });
    await expect(page.getByRole('radio')).toHaveCount(0);
  });
}

test('a level the device management set is shown read only', async ({ page }) => {
  await page.goto('/?harness&at=/settings/privacy&telemetryPolicy=managed&telemetry=errors');
  await expect(page.getByTestId('privacy-managed-level')).toHaveText('Send error reports: Errors', { timeout: 150_000 });
  await expect(page.getByTestId('privacy-hidden-reason')).toHaveText('Managed by your organization.');
  await expect(page.getByRole('radio')).toHaveCount(0);
  expect((await recorded(page)).hostCalls).not.toContain('telemetry_set_level');
});
