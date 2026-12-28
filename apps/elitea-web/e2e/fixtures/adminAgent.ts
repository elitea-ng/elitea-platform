/**
 * The stub MCP client of the administration journeys: it signs in through the
 * consent page of the stack and calls tools of the administration endpoint.
 * Shared by the journeys of the plan pages (ADR-0064, issues 3821 and 3836).
 */
import { createHash, randomBytes } from 'node:crypto';

import { expect, type Page } from '@playwright/test';

import { API_BASE } from './api';
import { BASE_URL } from '../../playwright.config';

export const CLIENT_ID = 'e2e.admin.agent';
export const REDIRECT_URI = 'http://127.0.0.1/callback';
export const RESOURCE = `${BASE_URL}/mcp/console`;
export const PROTOCOL = '2025-11-25';

/**
 * Signs the stub client in with every area permission the consent offers.
 *
 * In a tab of its own: the consent ends in a redirect to the client's loopback
 * address, where nothing listens (a route does not see a redirect). In the
 * test's own tab, the error page of that redirect can interrupt the next goto.
 */
export async function agentToken(owner: Page): Promise<string> {
  const page = await owner.context().newPage();
  try {
    return await signInAgent(page);
  } finally {
    await page.close();
  }
}

async function signInAgent(page: Page): Promise<string> {
  const verifier = randomBytes(32).toString('base64url');
  await page.route('http://127.0.0.1/**', (route) => route.fulfill({ status: 200, body: 'signed in' }));
  const callback = page.waitForRequest((request) => request.url().startsWith(`${REDIRECT_URI}?`), { timeout: 60_000 });
  const authorize = new URL(`${API_BASE}/auth/native/authorize`);
  authorize.search = new URLSearchParams({
    response_type: 'code',
    client_id: CLIENT_ID,
    redirect_uri: REDIRECT_URI,
    state: randomBytes(16).toString('base64url'),
    code_challenge: createHash('sha256').update(verifier).digest('base64url'),
    code_challenge_method: 'S256',
    resource: RESOURCE,
  }).toString();
  await page.goto(authorize.toString());
  await expect(page.getByTestId('native-consent-summary')).toBeVisible({ timeout: 20_000 });
  const offered = await page
    .locator('input[name="scope"]')
    .evaluateAll((boxes) => boxes.map((box) => (box as HTMLInputElement).value));
  for (const value of offered.filter((scope) => /:(read|write)$/.test(scope))) {
    await page.locator(`input[name="scope"][value="${value}"]`).setChecked(true);
  }
  await page.getByTestId('native-consent-allow').click();
  const token = await page.request.post(`${API_BASE}/auth/native/token`, {
    form: {
      grant_type: 'authorization_code',
      code: new URL((await callback).url()).searchParams.get('code') ?? '',
      redirect_uri: REDIRECT_URI,
      client_id: CLIENT_ID,
      code_verifier: verifier,
      resource: RESOURCE,
    },
  });
  expect(token.status(), 'the token exchange').toBe(200);
  return ((await token.json()) as { access_token: string }).access_token;
}

export interface ToolAnswer {
  readonly result?: { readonly isError?: boolean; readonly structuredContent?: Record<string, unknown> };
}

export async function callTool(page: Page, token: string, name: string, args: Record<string, unknown>): Promise<ToolAnswer> {
  const response = await page.request.post(RESOURCE, {
    headers: { Authorization: `Bearer ${token}`, 'MCP-Protocol-Version': PROTOCOL },
    data: { jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: args } },
  });
  expect(response.status(), `${name}: ${await response.text()}`).toBe(200);
  return (await response.json()) as ToolAnswer;
}

