/**
 * Journey: a critical action from an older sign-in goes through a fresh
 * sign-in and comes back to the action, which then succeeds with what the
 * person had entered, reason included (ADR-0059 R4.1, issue 2547).
 *
 * The global administrator gives a seeded person (`scripts/e2e-stack.sh
 * seed`, "recent sign-in fixtures", one per browser project) an
 * administration role on the Users page: `set_admin_role` is a critical
 * action. The first send of it is answered with the server's refusal for a
 * sign-in older than the window (401 `reauthentication_required`, with the
 * window and the OIDC method in the headers). That one answer is played back
 * by the journey: the E2E stacks set a 24h window
 * (`ELITEA_SESSION_REAUTHENTICATION_MAX_AGE`, so the other journeys' setup
 * sessions keep their critical actions for a whole shard), and the mock
 * identity provider always states the authorization time as now, so a real
 * session older than the window cannot be made here. The server's own
 * refusal of an older session is proven by
 * services/elitea-main/internal/api/critical_action_reauth_route_test.go.
 *
 * The page runs in a browser context of its own, signed in as the
 * administrator here (`signInThroughOidc`): the limited sign-in upgrades the
 * session it starts from and rotates its cookie (#2597), so on the shared
 * admin state it would sign out every other worker (`session_unknown`).
 * The API helpers keep the shared state, which nothing here rotates.
 *
 * Everything after that answer is real: the console keeps the write, sends
 * the browser through `/auth/oidc/login?max_age=…` to `oidc-provider-mock`,
 * comes back to the Users page, offers to finish the action, and the replayed
 * write is answered by the server and changes the person's roles.
 */
import { test, expect, type APIRequestContext } from '@playwright/test';

import { API_BASE } from '../../fixtures/api';
import { API_REASON_HEADERS, confirmDangerousAction } from '../../fixtures/dangerousAction';
import { signInThroughOidc } from '../../fixtures/session';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.admin });

const USERS_URL = `${API_BASE}/admin/auth_users/administration`;
const ADMIN_EMAIL = 'e2e-admin@autotest.local';
const OIDC_HOST = new RegExp(`oidc\\.localhost:${process.env['E2E_OIDC_PORT'] ?? '9400'}`);
const WINDOW_SECONDS = 900;

function subjectFor(projectName: string): string {
  return projectName === 'chromium' ? 'e2e-reauth-chromium@autotest.local' : 'e2e-reauth-webkit@autotest.local';
}

interface ListedUser {
  readonly id: number;
  readonly email: string;
  readonly admin_roles: readonly string[];
}

async function listedUser(request: APIRequestContext, email: string): Promise<ListedUser> {
  const response = await request.get(`${USERS_URL}?limit=20&offset=0&search=${encodeURIComponent(email)}`);
  expect(response.status(), await response.text()).toBe(200);
  const row = ((await response.json()) as { rows: ListedUser[] }).rows.find((entry) => entry.email === email);
  expect(row, `the seed must carry ${email}`).toBeTruthy();
  return row!;
}

async function setRoles(request: APIRequestContext, userId: number, roleNames: readonly string[]): Promise<void> {
  const response = await request.post(USERS_URL, {
    headers: API_REASON_HEADERS,
    data: { action: 'set_admin_role', user_id: userId, role_names: roleNames },
  });
  expect(response.status(), await response.text()).toBe(200);
}

test('a critical action from an older sign-in goes through the sign-in and comes back to succeed', async ({
  browser,
  request,
}, testInfo) => {
  test.setTimeout(120_000);
  const subject = subjectFor(testInfo.project.name);
  const { id } = await listedUser(request, subject);
  await setRoles(request, id, []);

  // A session of this test's own, never the shared admin state.
  const context = await browser.newContext({ storageState: undefined });
  const page = await context.newPage();

  // The first set_admin_role is answered as the server answers a sign-in
  // older than the window; every later request reaches the server.
  let refused = 0;
  await page.route('**/api/v2/admin/auth_users/administration', async (route) => {
    const sent = route.request();
    if (refused === 0 && sent.method() === 'POST' && (sent.postData() ?? '').includes('set_admin_role')) {
      refused += 1;
      await route.fulfill({
        status: 401,
        contentType: 'application/json',
        headers: {
          'X-Elitea-Reauthentication-Max-Age': String(WINDOW_SECONDS),
          'X-Elitea-Reauthentication-Method': 'oidc',
        },
        body: JSON.stringify({
          error: {
            type: 'authentication_error',
            code: 'reauthentication_required',
            message: 'this action needs a recent sign-in; sign in again and retry',
          },
        }),
      });
      return;
    }
    await route.continue();
  });

  try {
    await signInThroughOidc(page, ADMIN_EMAIL, '/admin/app/users');
    await page.getByTestId('admin-users-search').fill(subject);
    const pickers = page.getByRole('main').getByRole('combobox', { name: 'Administration roles' });
    const picker = page.getByRole('main').getByRole('row').filter({ hasText: subject }).getByRole('combobox', {
      name: 'Administration roles',
    });
    await expect(pickers).toHaveCount(1, { timeout: 20_000 });
    await expect(picker).toHaveText('None');
    await openMuiSelect(picker);
    await page.getByRole('option', { name: /^Security auditor/ }).click();
    await page.keyboard.press('Escape');
    await confirmDangerousAction(page, subject, { code: 'request', text: 'e2e recent sign-in journey' });

    // The console leaves for the limited sign-in the server named.
    await page.waitForURL(OIDC_HOST, { timeout: 20_000 });
    expect(new URL(page.url()).searchParams.get('max_age')).toBe(String(WINDOW_SECONDS));
    expect(refused).toBe(1);
    await page.getByLabel('Subject').fill(ADMIN_EMAIL);
    await page.getByRole('button', { name: 'Authorize', exact: true }).click();

    // Back on the Users page, the kept action is offered once.
    await page.waitForURL(`${BASE_URL}/admin/app/users**`, { timeout: 20_000 });
    const dialog = page.getByTestId('admin-critical-replay-dialog');
    await expect(dialog).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('admin-critical-replay-action')).toContainText('set_admin_role');

    const replayed = page.waitForResponse(
      (answer) => answer.url().includes('/admin/auth_users/administration') && answer.request().method() === 'POST',
    );
    await dialog.getByRole('button', { name: 'Finish' }).click();
    const answer = await replayed;
    expect(answer.status(), await answer.text()).toBe(200);
    const body = answer.request().postDataJSON() as { role_names?: readonly string[]; reason_code?: string; reason?: string };
    expect(body.role_names).toEqual(['security_auditor']);
    expect(body.reason_code).toBe('request');
    expect(body.reason).toBe('e2e recent sign-in journey');
    await expect(dialog).toBeHidden();
    await expect.poll(async () => [...(await listedUser(request, subject)).admin_roles]).toEqual(['security_auditor']);
  } finally {
    await context.close();
    await setRoles(request, id, []);
  }
});
