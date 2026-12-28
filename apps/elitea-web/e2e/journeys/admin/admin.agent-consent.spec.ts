/**
 * Journey: an administrator approves an MCP client on the native consent page,
 * and the client reaches the administration MCP endpoint with exactly the
 * permission that was approved (ADR-0064 M0.3, issue 3812).
 *
 * The client is a stub: this test is the program that opened the browser. It
 * is registered in the clients file of the stack
 * (deploy/e2e-native-clients/clients.json), so this journey does not
 * depend on the console registering one, and the seed turns agentic administration on.
 *
 * The page runs in a browser context of its own: the consent needs a sign-in
 * within the last 15 minutes, and a shard is longer than that.
 */
import { createHash, randomBytes } from 'node:crypto';

import { test, expect } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { API_BASE } from '../../fixtures/api';
import { signInThroughOidc } from '../../fixtures/session';
import { BASE_URL } from '../../../playwright.config';

const CLIENT_ID = 'e2e.admin.agent';
const REDIRECT_URI = 'http://127.0.0.1/callback';
const RESOURCE = `${BASE_URL}/mcp/console`;
const READ_SCOPE = 'admin:people_access:read';
const WRITE_SCOPE = 'admin:people_access:write';

test.use({ storageState: { cookies: [], origins: [] } });

test('MCP client: the consent page grants only what the administrator ticks', async ({ page }) => {
  test.setTimeout(90_000);
  await signInThroughOidc(page, 'e2e-admin@autotest.local');

  const verifier = randomBytes(32).toString('base64url');
  const state = randomBytes(16).toString('base64url');
  // The client's loopback listener.
  await page.route('http://127.0.0.1/**', (route) => route.fulfill({ status: 200, body: 'signed in' }));
  const callback = page.waitForRequest((request) => request.url().startsWith(`${REDIRECT_URI}?`), {
    timeout: 60_000,
  });
  const authorize = new URL(`${API_BASE}/auth/native/authorize`);
  authorize.search = new URLSearchParams({
    response_type: 'code',
    client_id: CLIENT_ID,
    redirect_uri: REDIRECT_URI,
    state,
    code_challenge: createHash('sha256').update(verifier).digest('base64url'),
    code_challenge_method: 'S256',
    resource: RESOURCE,
  }).toString();
  await page.goto(authorize.toString());

  /* ── what the page offers ───────────────────────────────────────────── */
  await expect(page.getByTestId('native-consent-summary')).toContainText('E2E Agent', { timeout: 20_000 });
  const scope = (name: string) => page.locator(`input[name="scope"][value="${name}"]`);
  await expect(scope(READ_SCOPE)).toBeChecked();
  await expect(scope(WRITE_SCOPE)).not.toBeChecked();
  await expect(scope('admin:personal_data')).not.toBeChecked();
  const name = page.getByLabel('Session name');
  await expect(name).toHaveValue(/^E2E Agent/);
  await checkA11y(page);

  /* ── the administrator keeps one permission and names the session ───── */
  // The names are read first: a `:checked` locator loses its matches while the
  // boxes are cleared.
  const ticked = await page
    .locator('input[name="scope"]:checked')
    .evaluateAll((boxes) => boxes.map((box) => (box as HTMLInputElement).value));
  for (const value of ticked.filter((value) => value !== READ_SCOPE)) await scope(value).setChecked(false);
  await expect(page.locator('input[name="scope"]:checked')).toHaveCount(1);
  const sessionName = `E2E agent ${state.slice(0, 8)}`;
  await name.fill(sessionName);
  await page.getByTestId('native-consent-allow').click();
  const answered = new URL((await callback).url());
  expect(answered.searchParams.get('state')).toBe(state);
  expect(answered.searchParams.get('iss')).toBe(BASE_URL);

  /* ── the client redeems the code and calls the endpoint ─────────────── */
  const token = await page.request.post(`${API_BASE}/auth/native/token`, {
    form: {
      grant_type: 'authorization_code',
      code: answered.searchParams.get('code') ?? '',
      redirect_uri: REDIRECT_URI,
      client_id: CLIENT_ID,
      code_verifier: verifier,
      resource: RESOURCE,
    },
  });
  expect(token.status(), 'the token exchange').toBe(200);
  const grant = (await token.json()) as { access_token: string; refresh_token: string; scope: string; device_id: string };
  expect(grant.scope).toBe(READ_SCOPE);
  const initialized = await page.request.post(RESOURCE, {
    headers: { Authorization: `Bearer ${grant.access_token}` },
    data: {
      jsonrpc: '2.0',
      id: 1,
      method: 'initialize',
      params: { protocolVersion: '2025-11-25', capabilities: {}, clientInfo: { name: 'e2e', version: '1' } },
    },
  });
  expect(initialized.status(), await initialized.text()).toBe(200);

  /* ── the session is in the person's device list; sign it out ────────── */
  const devices = await page.request.get(`${API_BASE}/auth/native/devices`);
  expect(((await devices.json()) as { devices: { id: string; device_name: string }[] }).devices).toContainEqual(
    expect.objectContaining({ id: grant.device_id, device_name: sessionName }),
  );
  const revoked = await page.request.post(`${API_BASE}/auth/native/revoke`, {
    form: { token: grant.refresh_token, client_id: CLIENT_ID },
  });
  expect(revoked.status()).toBe(200);
});
