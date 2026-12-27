/**
 * Journey: a global administrator registers an MCP client in the console, the
 * client signs in, the session is in Settings › Devices and in the
 * administrator's drawer with its permissions, and Revoke ends it (ADR-0064
 * decision 4, issue 3814).
 *
 * The client is a stub: this test is the program that opened the browser. The
 * page runs in a browser context of its own, because the consent needs a
 * sign-in within the last 15 minutes.
 */
import { createHash, randomBytes } from 'node:crypto';

import { test, expect } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { API_BASE } from '../../fixtures/api';
import { confirmDangerousAction } from '../../fixtures/dangerousAction';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { signInThroughOidc } from '../../fixtures/session';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

const REDIRECT_URI = 'http://127.0.0.1/callback';
const RESOURCE = `${BASE_URL}/mcp/admin`;
const READ_SCOPE = 'admin:people_access:read';
const CLIENTS_URL = `${API_BASE}/admin/native_clients/administration`;

test.use({ storageState: { cookies: [], origins: [] } });

const created = new Set<string>();

test.afterAll(async ({ browser }) => {
  const context = await browser.newContext({ storageState: STORAGE_STATE.admin });
  try {
    for (const id of created) {
      const response = await context.request.delete(`${CLIENTS_URL}/${encodeURIComponent(id)}`);
      expect([200, 404], `cleanup ${id}: ${response.status()}`).toContain(response.status());
    }
  } finally {
    await context.close();
  }
});

test('MCP client: register, sign in, see the session and revoke it', async ({ page }, testInfo) => {
  test.setTimeout(120_000);
  const suffix = `${testInfo.project.name.replace(/[^a-z0-9]/gi, '').toLowerCase()}${Date.now()}`;
  const clientId = `e2e.agent.${suffix}`;
  const clientName = `E2E MCP ${suffix}`;
  await signInThroughOidc(page, 'e2e-admin@autotest.local');

  /* ── register, with a reason ────────────────────────────────────────── */
  await page.goto(`${BASE_URL}/admin/app/client-applications`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('admin-native-clients-add').click();
  const dialog = page.getByTestId('native-client-dialog');
  await openMuiSelect(dialog.getByRole('combobox', { name: 'Kind' }));
  await page.getByRole('option', { name: 'MCP client' }).click();
  await dialog.getByTestId('native-client-id').fill(clientId);
  await dialog.getByTestId('native-client-display-name').fill(clientName);
  await dialog.getByTestId('native-client-redirect-uris').fill(REDIRECT_URI);
  await checkA11y(page);
  const saved = page.waitForResponse((response) => response.request().method() === 'PUT' && response.url().includes(clientId));
  await dialog.getByTestId('native-client-save').click();
  await confirmDangerousAction(page, clientName);
  expect((await saved).status()).toBe(200);
  created.add(clientId);
  await expect(page.getByTestId(`native-client-row-${clientId}`)).toContainText('MCP client');

  /* ── the client signs in ────────────────────────────────────────────── */
  const verifier = randomBytes(32).toString('base64url');
  // In a tab of its own: the consent ends in a redirect to the client's loopback
  // address, where nothing listens (a route does not see a redirect). In the
  // test's own tab, the error page of that redirect can interrupt the next goto.
  const clientTab = await page.context().newPage();
  const callback = clientTab.waitForRequest((request) => request.url().startsWith(`${REDIRECT_URI}?`), { timeout: 60_000 });
  const authorize = new URL(`${API_BASE}/auth/native/authorize`);
  authorize.search = new URLSearchParams({
    response_type: 'code',
    client_id: clientId,
    redirect_uri: REDIRECT_URI,
    state: randomBytes(16).toString('base64url'),
    code_challenge: createHash('sha256').update(verifier).digest('base64url'),
    code_challenge_method: 'S256',
    resource: RESOURCE,
  }).toString();
  await clientTab.goto(authorize.toString());
  await expect(clientTab.getByTestId('native-consent-summary')).toContainText(clientName, { timeout: 20_000 });
  const sessionName = `Session ${suffix}`;
  await clientTab.getByLabel('Session name').fill(sessionName);
  await clientTab.getByTestId('native-consent-allow').click();
  const token = await page.request.post(`${API_BASE}/auth/native/token`, {
    form: {
      grant_type: 'authorization_code',
      code: new URL((await callback).url()).searchParams.get('code') ?? '',
      redirect_uri: REDIRECT_URI,
      client_id: clientId,
      code_verifier: verifier,
      resource: RESOURCE,
    },
  });
  await clientTab.close();
  expect(token.status(), 'the token exchange').toBe(200);
  const grant = (await token.json()) as { access_token: string; device_id: string };
  const call = () =>
    page.request.post(RESOURCE, {
      headers: { Authorization: `Bearer ${grant.access_token}` },
      data: {
        jsonrpc: '2.0',
        id: 1,
        method: 'initialize',
        params: { protocolVersion: '2025-11-25', capabilities: {}, clientInfo: { name: 'e2e', version: '1' } },
      },
    });
  expect((await call()).status()).toBe(200);

  /* ── the administrator's drawer shows the session ───────────────────── */
  await page.goto(`${BASE_URL}/admin/app/users`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('admin-users-search').fill('e2e-admin@autotest.local');
  const userRow = page.getByRole('row').filter({ hasText: 'e2e-admin@autotest.local' });
  // The search answers after a pause and moves the buttons of the row: click when only this row is left.
  await expect(page.getByRole('table').getByRole('row')).toHaveCount(2, { timeout: 20_000 });
  await userRow.getByRole('button', { name: 'Devices' }).click();
  await expect(page.getByTestId(`native-device-row-${grant.device_id}`)).toContainText(READ_SCOPE, { timeout: 15_000 });

  /* ── the person's own list; revoke ends the session ─────────────────── */
  await page.goto(`${BASE_URL}/app/settings/devices`, { waitUntil: 'domcontentloaded' });
  const row = page.getByTestId(`native-device-row-${grant.device_id}`);
  await expect(row).toContainText(sessionName, { timeout: 15_000 });
  await expect(row).toContainText(clientName);
  await expect(row).toContainText(READ_SCOPE);
  await expect(page.locator('body')).not.toContainText(grant.access_token);
  await row.getByRole('button', { name: `Revoke ${sessionName}` }).click();
  await page.getByTestId('native-device-revoke-dialog').getByRole('button', { name: 'Revoke' }).click();
  await expect(row).toBeHidden({ timeout: 10_000 });
  expect((await call()).status()).toBe(401);
});
