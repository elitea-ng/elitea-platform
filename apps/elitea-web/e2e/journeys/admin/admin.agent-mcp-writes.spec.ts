/**
 * Journey: an MCP client plans, and the person decides on the pages of the
 * console (ADR-0064 section 5, issue 3828).
 *
 * The Go client of `conformance/adminmcp` runs the write journeys of every
 * built-in role and drives the routes of these pages itself. This journey is the
 * page half, for the global administrator, in a browser:
 *
 *  1. `plan_onboard_team` on 2026-07-28 with a client that opens pages: the
 *     question is the plan page; the person confirms the plan there, and only
 *     then does the client's apply create the project and its members.
 *  2. `plan_add_llm_provider` on 2025-06-18: apply_plan answers the link of the
 *     slot; the person enters the key on the slot page, which never shows it,
 *     and applies the critical plan on its page, in the console.
 *  3. The result of each plan is read back: the project with its members, the
 *     provider with its sealed key and its model with their prices.
 *  4. No page the journey opens, and no answer the pages read, holds the key or a
 *     token.
 *
 * It uses names of its own (`e2e-pw-...`) and changes nothing another journey
 * reads. It runs in the `admin-mcp-reads` project, after the reads journey.
 */
import { createHash, randomBytes } from 'node:crypto';

import { test, expect, type Page } from '@playwright/test';

import { API_BASE } from '../../fixtures/api';
import { confirmDangerousAction } from '../../fixtures/dangerousAction';
import { signInThroughOidc } from '../../fixtures/session';
import { BASE_URL } from '../../../playwright.config';

const CLIENT_ID = 'e2e.admin.agent';
const REDIRECT_URI = 'http://127.0.0.1/callback';
const RESOURCE = `${BASE_URL}/mcp/admin`;
const GLOBAL_ADMIN = 'e2e-global-admin@autotest.local';
const TOKEN_SHAPE = /eln(?:at|rt|ac)_[A-Za-z0-9_-]{43}/;

test.use({ storageState: { cookies: [], origins: [] } });

async function agentToken(owner: Page): Promise<string> {
  const page = await owner.context().newPage();
  try {
    return await signInAgent(page);
  } finally {
    await page.close();
  }
}

/** The consent of the stub client, with every box the page offers ticked. */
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

interface Answer {
  readonly result?: {
    readonly isError?: boolean;
    readonly resultType?: string;
    readonly requestState?: string;
    readonly inputRequests?: Record<string, { params?: { mode?: string; url?: string } }>;
    readonly structuredContent?: Record<string, unknown>;
  };
}

/** One tools/call in the way the version has it; 2026-07-28 declares that the client opens pages. */
async function callTool(
  page: Page,
  token: string,
  version: string,
  name: string,
  args: Record<string, unknown>,
): Promise<NonNullable<Answer['result']>> {
  const headers: Record<string, string> = { Authorization: `Bearer ${token}`, 'MCP-Protocol-Version': version };
  const params: Record<string, unknown> = { name, arguments: args };
  if (version === '2026-07-28') {
    headers['Mcp-Method'] = 'tools/call';
    headers['Mcp-Name'] = name;
    params['_meta'] = {
      'io.modelcontextprotocol/protocolVersion': version,
      'io.modelcontextprotocol/clientCapabilities': { elicitation: { url: {} } },
    };
  }
  const response = await page.request.post(RESOURCE, {
    headers,
    data: { jsonrpc: '2.0', id: 1, method: 'tools/call', params },
  });
  expect(response.status(), `${name}: ${await response.text()}`).toBe(200);
  return ((await response.json()) as Answer).result ?? {};
}

/** What the pages read must hold neither the key nor a token. */
function watchAnswers(page: Page, secret: string): () => Promise<void> {
  const bodies: Promise<string>[] = [];
  page.on('response', (response) => {
    if (response.url().includes('/api/v2/admin/')) bodies.push(response.text().catch(() => ''));
  });
  return async () => {
    for (const body of await Promise.all(bodies)) {
      expect(body, 'an answer the pages read').not.toContain(secret);
      expect(body, 'an answer the pages read').not.toMatch(TOKEN_SHAPE);
    }
  };
}

async function expectPageWithout(page: Page, secret: string, what: string): Promise<void> {
  const html = await page.content();
  expect(html, what).not.toContain(secret);
  expect(html, what).not.toMatch(TOKEN_SHAPE);
}

test('MCP writes: the person confirms on the plan page, enters the key on the slot page and applies in the console', async ({ page }) => {
  test.setTimeout(240_000);
  const run = randomBytes(4).toString('hex');
  const key = `sk-e2e-pw-${randomBytes(16).toString('hex')}`;
  await signInThroughOidc(page, GLOBAL_ADMIN);
  const token = await agentToken(page);
  const answersAreClean = watchAnswers(page, key);

  /* ── 1. onboarding a team: confirmed on the plan page ───────────────── */
  const projectName = `e2e-pw-team-${run}`;
  const members = [{ email: 'e2e-member@autotest.local', role: 'viewer' }];
  const onboard = (await callTool(page, token, '2026-07-28', 'plan_onboard_team', { project_name: projectName, members }))
    .structuredContent ?? {};
  const onboardId = String(onboard['plan_id']);
  expect(onboardId).toMatch(/^pl_[0-9a-f]{32}$/);
  expect(onboard['level']).toBe('access');
  const pageUrl = `${BASE_URL}/admin/app/plans/${onboardId}`;
  expect(onboard['console_url']).toBe(pageUrl);

  // The client opens pages, so the answer is the question that names the page.
  const asked = await callTool(page, token, '2026-07-28', 'apply_plan', { plan_id: onboardId });
  expect(asked.resultType, 'the answer of apply_plan to a plan that grants access').toBe('input_required');
  expect(asked.inputRequests?.[onboardId]?.params?.mode).toBe('url');
  expect(asked.inputRequests?.[onboardId]?.params?.url).toBe(pageUrl);

  await page.goto(pageUrl, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('agent-plan-summary')).toContainText(projectName, { timeout: 20_000 });
  await expect(page.getByTestId('agent-plan-state')).toHaveText('Open');
  await page.getByTestId('agent-plan-decide').click();
  await confirmDangerousAction(page, projectName);
  await expect(page.getByTestId('agent-plan-decide')).toHaveCount(0, { timeout: 20_000 });
  await expectPageWithout(page, key, 'the page of the onboarding plan');

  // The page confirmed and applied nothing: the client's next call applies.
  const before = await page.request.get(`${API_BASE}/elitea_core/project_budgets/administration?limit=20&search=${encodeURIComponent(projectName)}`);
  expect(((await before.json()) as { rows: unknown[] }).rows, 'the project before the client applies').toHaveLength(0);
  const done = await callTool(page, token, '2026-07-28', 'apply_plan', { plan_id: onboardId });
  expect(done.isError, JSON.stringify(done.structuredContent)).toBeFalsy();
  expect(done.structuredContent?.['state']).toBe('applied');

  const after = await page.request.get(`${API_BASE}/elitea_core/project_budgets/administration?limit=20&search=${encodeURIComponent(projectName)}`);
  const projects = ((await after.json()) as { rows: { project_id: string; name: string }[] }).rows.filter((row) => row.name === projectName);
  expect(projects, 'the project of the onboarding').toHaveLength(1);
  const people = await page.request.get(`${API_BASE}/admin/users/administration/${projects[0]?.project_id ?? ''}?limit=100`);
  const rows = ((await people.json()) as { rows: { email: string; roles: string[] }[] }).rows;
  expect(rows.find((row) => row.email === members[0]?.email)?.roles).toContain('viewer');

  await page.goto(pageUrl, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('agent-plan-state')).toHaveText('Applied', { timeout: 20_000 });

  /* ── 2. a provider: the key on the slot page, applied in the console ── */
  const label = `e2e-pw-provider-${run}`;
  const model = `e2e-pw-model-${run}`;
  const planned = (
    await callTool(page, token, '2025-06-18', 'plan_add_llm_provider', {
      name: label,
      provider_type: 'open_ai',
      api_base: 'http://autotest.invalid/v1',
      models: [
        { title: model, name: model, kind: 'llm', context_window: 8192, max_output_tokens: 1024, input_price_per_1m_tokens: 1.25, output_price_per_1m_tokens: 2.5 },
      ],
    })
  ).structuredContent ?? {};
  const providerId = String(planned['plan_id']);
  expect(planned['level']).toBe('critical');
  expect(planned['state']).toBe('pending_slots');

  // The older version answers the link of the slot, not a question.
  const waiting = (await callTool(page, token, '2025-06-18', 'apply_plan', { plan_id: providerId })).structuredContent ?? {};
  expect(waiting['status']).toBe('value_required');
  const slotUrl = `${BASE_URL}/admin/app/plans/${providerId}/slots/0`;
  expect((waiting['slots'] as { url: string }[])[0]?.url).toBe(slotUrl);

  await page.goto(slotUrl, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('agent-slot-value')).toHaveAttribute('type', 'password', { timeout: 20_000 });
  await page.getByTestId('agent-slot-value').fill(key);
  await page.getByTestId('agent-slot-save').click();
  await expect(page.getByTestId('agent-slot-fingerprint')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('agent-slot-value')).toHaveValue('');
  await expectPageWithout(page, key, 'the slot page after the key was saved');

  await page.getByTestId('agent-slot-plan').click();
  await expect(page.getByTestId('agent-plan-state')).toHaveText('Open', { timeout: 20_000 });
  await expect(page.getByTestId('agent-plan-slot-0')).toContainText('Set');
  await expectPageWithout(page, key, 'the page of the provider plan');
  // A critical plan is applied here, by the person; the client's call never does.
  const target = (await page.getByTestId('agent-plan-target').innerText()).trim();
  await page.getByTestId('agent-plan-decide').click();
  await confirmDangerousAction(page, target);
  await expect(page.getByTestId('agent-plan-state')).toHaveText('Applied', { timeout: 60_000 });
  await expectPageWithout(page, key, 'the page of the applied provider plan');

  // The result: the provider with its address and a sealed key, the model, the prices.
  const providers = await page.request.get(`${API_BASE}/admin/gateway/providers`);
  const provider = ((await providers.json()) as { items: { elitea_title: string; type: string; endpoint: string; secrets: { set: boolean; sealed: boolean }[] }[] }).items.find(
    (item) => item.elitea_title === label,
  );
  expect(provider?.type).toBe('open_ai');
  expect(provider?.endpoint).toBe('http://autotest.invalid/v1');
  expect(provider?.secrets.some((secret) => secret.set && secret.sealed)).toBe(true);
  const stored = await page.request.get(`${API_BASE}/admin/gateway/platform_models`);
  const stored1 = ((await stored.json()) as { items: { elitea_title: string; credential_name: string; model_name: string }[] }).items.find(
    (item) => item.elitea_title === model,
  );
  expect(stored1?.credential_name).toBe(label);
  expect(stored1?.model_name).toBe(model);
  const priced = await page.request.get(`${API_BASE}/admin/gateway/models?limit=50&q=${encodeURIComponent(model)}`);
  const price = ((await priced.json()) as { items: { model_name: string; input_cost_per_1m_tokens: number | null; output_cost_per_1m_tokens: number | null }[] }).items.find(
    (item) => item.model_name === model,
  );
  expect(price?.input_cost_per_1m_tokens).toBeCloseTo(1.25, 2);
  expect(price?.output_cost_per_1m_tokens).toBeCloseTo(2.5, 2);

  // The client sees the plan as applied, and its answer holds no key.
  const shown = await callTool(page, token, '2025-06-18', 'show_plan', { plan_id: providerId });
  expect(shown.structuredContent?.['state']).toBe('applied');
  expect(JSON.stringify(shown)).not.toContain(key);
  await answersAreClean();
});
