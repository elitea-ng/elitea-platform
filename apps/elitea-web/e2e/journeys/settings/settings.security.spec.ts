/**
 * Journey: Settings › Security (ADR-0058 E5.11, issue 2413).
 *
 * A project administrator opens the selected project's security signals in
 * the project settings. Every request the page sends is logged, and the
 * journey asserts on that log: no security request reaches a central route
 * (`/api/v2/console/security...`), every security signal read names the
 * selected project in its path and none sends a `project_id` filter. So the
 * page can show neither a platform signal nor another project's. (The shell
 * itself reads some central routes for every page, the image policy for
 * one; those are not this page's and are not asserted on.)
 *
 * The persona is the administrator: project 1 carries per-project rows,
 * which suppress the central grant of shared 0327, so the e2e seed
 * (`scripts/e2e-stack.sh`) lists `security.signals.project.view` for project
 * 1's admin role; the member is the project's editor, so it has no Security
 * row. The e2e stack configures no signal key, so its ledger may hold no
 * signal: the journey asserts the page's state from the route's own answer,
 * never a fixed count.
 */
import { test, expect, type Request } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.admin });

const SECURITY_PAGE = `${BASE_URL}/app/settings/security`;

test('a project administrator sees only the selected project’s signals, through the project routes', async ({ page }) => {
  const requests: Request[] = [];
  page.on('request', (request) => requests.push(request));
  const listed = page.waitForResponse((r) =>
    /\/api\/v2\/elitea_core\/security_signals\/prompt_lib\/[0-9a-f-]{36}$/.test(new URL(r.url()).pathname),
  );

  await page.goto(SECURITY_PAGE, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('settings-security')).toBeVisible({ timeout: 20_000 });
  // The selected project is the page's own answer: the persona's selection, not an assumed default.
  const projectId = await page.getByTestId('settings-security').getAttribute('data-project-id');
  expect(projectId, 'a project is selected').toMatch(/^[0-9a-f-]{36}$/);
  const read = await listed;
  expect(read.status(), await read.text()).toBe(200);
  const body = (await read.json()) as { signals: { signal_id: string; project_id: string | null }[] };
  // The server answers only the path's project: never the platform, never another.
  expect(body.signals.every((signal) => signal.project_id === projectId)).toBe(true);

  if (body.signals.length === 0) {
    await expect(page.getByTestId('security-signals-empty')).toBeVisible();
  } else {
    await expect(page.getByTestId('security-signals-table')).toBeVisible();
    const first = body.signals[0]!.signal_id;
    await page.getByTestId(`security-signal-row-${first}`).click();
    await expect(page.getByTestId('security-signal-drawer')).toHaveAttribute('data-signal-id', first);
    // The project view shows the triage state, never the console's form.
    await expect(page.getByTestId('security-signal-review-form')).toHaveCount(0);
  }
  // No project filter: the project is the path's.
  await expect(page.getByTestId('security-signals-project')).toHaveCount(0);

  const api = requests.map((request) => new URL(request.url())).filter((url) => url.pathname.startsWith('/api/v2/'));
  const central = api.filter((url) => url.pathname.startsWith('/api/v2/console/security'));
  expect(central.map((url) => url.pathname)).toEqual([]);
  const signalReads = api.filter((url) => url.pathname.includes('/security_signals/'));
  expect(signalReads.length).toBeGreaterThan(0);
  for (const url of signalReads) {
    expect(url.pathname, 'every signal read is the selected project’s').toMatch(
      new RegExp(`/api/v2/elitea_core/security_signals/prompt_lib/${String(projectId)}(/|$)`),
    );
    expect(url.searchParams.get('project_id')).toBeNull();
  }
});

test('the Security row is in the project settings drawer for a holder of the permission', async ({ page }) => {
  await page.goto(`${BASE_URL}/app/settings/project-general`, { waitUntil: 'domcontentloaded' });
  const row = page.getByRole('button', { name: 'Security', exact: true });
  await expect(row).toBeVisible({ timeout: 20_000 });
  await row.click();
  await expect(page).toHaveURL(/\/app\/settings\/security$/);
  await expect(page.getByTestId('settings-security')).toBeVisible();
});
