/**
 * Journey: the page of a plan an agent made (ADR-0064 section 5, issue 3821).
 *
 * The first test is the real thing: an MCP client signs in, plans a budget
 * change and gives its person the link; the page shows the plan, opening it
 * applies nothing, another administrator does not find it, and Discard ends it.
 * No tool of this release plans a dangerous or a critical change, so the
 * confirmation and the console apply answer from the contract's shape: those
 * rules are held by the Go tests over PostgreSQL.
 */
import { createHash, randomBytes } from 'node:crypto';

import { test, expect, type Page } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { API_BASE } from '../../fixtures/api';
import { DEFAULT_PROJECT_ID } from '../../fixtures/project';
import { confirmDangerousAction } from '../../fixtures/dangerousAction';
import { signInThroughOidc } from '../../fixtures/session';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

const CLIENT_ID = 'e2e.admin.agent';
const REDIRECT_URI = 'http://127.0.0.1/callback';
const RESOURCE = `${BASE_URL}/mcp/admin`;
const PROTOCOL = '2025-11-25';

test.use({ storageState: { cookies: [], origins: [] } });

/**
 * Signs the stub client in with every area permission the consent offers.
 *
 * In a tab of its own: the consent ends in a redirect to the client's loopback
 * address, where nothing listens (a route does not see a redirect). In the
 * test's own tab, the error page of that redirect can interrupt the next goto.
 */
async function agentToken(owner: Page): Promise<string> {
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

interface ToolAnswer {
  readonly result?: { readonly isError?: boolean; readonly structuredContent?: Record<string, unknown> };
}

async function callTool(page: Page, token: string, name: string, args: Record<string, unknown>): Promise<ToolAnswer> {
  const response = await page.request.post(RESOURCE, {
    headers: { Authorization: `Bearer ${token}`, 'MCP-Protocol-Version': PROTOCOL },
    data: { jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: args } },
  });
  expect(response.status(), `${name}: ${await response.text()}`).toBe(200);
  return (await response.json()) as ToolAnswer;
}

test('agent plan: the person reads it, nobody else finds it, Discard ends it', async ({ page, browser }) => {
  test.setTimeout(120_000);
  await signInThroughOidc(page, 'e2e-admin@autotest.local');
  const token = await agentToken(page);
  const planned = await callTool(page, token, 'plan_set_budget', {
    project_id: DEFAULT_PROJECT_ID,
    monthly_limit: 1000 + Math.floor(Math.random() * 9000),
  });
  const plan = planned.result?.structuredContent ?? {};
  const planId = String(plan['plan_id']);
  expect(planId).toMatch(/^pl_[0-9a-f]{32}$/);
  expect(plan['console_url']).toBe(`${BASE_URL}/admin/app/plans/${planId}`);

  /* ── the page ───────────────────────────────────────────────────────── */
  const writes: string[] = [];
  page.on('request', (request) => {
    if (request.method() !== 'GET' && request.url().includes(planId)) writes.push(request.url());
  });
  await page.goto(String(plan['console_url']), { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('agent-plan-summary')).toContainText(`project ${DEFAULT_PROJECT_ID}`, { timeout: 20_000 });
  await expect(page.getByTestId('agent-plan-state')).toHaveText('Open');
  await expect(page.getByTestId('agent-plan-step-0')).toContainText('Not run');
  await expect(page.getByTestId('agent-plan-changes')).toBeVisible();
  await expect(page.getByTestId('agent-plan-decide')).toHaveCount(0);
  await checkA11y(page);
  expect(writes, 'opening the page writes nothing').toEqual([]);
  const shown = await callTool(page, token, 'show_plan', { plan_id: planId });
  expect(shown.result?.structuredContent?.['state']).toBe('ready');

  /* ── another administrator ──────────────────────────────────────────── */
  const other = await browser.newContext({ storageState: STORAGE_STATE.personas.llm_manager });
  try {
    const refused = await other.request.get(`${API_BASE}/admin/plans/${planId}`);
    expect(refused.status(), 'the plan of another person').toBe(404);
  } finally {
    await other.close();
  }

  /* ── discard ────────────────────────────────────────────────────────── */
  await page.getByTestId('agent-plan-discard').click();
  await expect(page.getByTestId('agent-plan-state')).toHaveText('Discarded');
  await expect(page.getByTestId('agent-plan-discard')).toHaveCount(0);
  const applied = await callTool(page, token, 'apply_plan', { plan_id: planId });
  expect(applied.result?.isError).toBe(true);
});

const STUB_ID = 'pl_0123456789abcdef0123456789abcdef';

function stubPlan(level: 'dangerous' | 'critical', over: Record<string, unknown> = {}) {
  return {
    id: STUB_ID,
    state: 'ready',
    decision: level === 'critical' ? 'apply' : 'confirm',
    tool: 'plan_example',
    client: CLIENT_ID,
    via: 'mcp',
    level,
    console_only: false,
    summary: 'Remove the model example-1.',
    target: 'example-1',
    people: null,
    projects: 3,
    slots: [] as Record<string, unknown>[],
    steps: [
      { index: 0, kind: 'k', summary: 'Remove the model.', danger: level, console_only: false, grants_access: false, status: 'not_run', error_code: '', created_id: '' },
    ],
    diff: [{ step: 0, field: 'model', before: 'example-1' }],
    digest: 'a'.repeat(64),
    confirmation: null,
    outcome_code: '',
    created_at: new Date().toISOString(),
    expires_at: new Date(Date.now() + 1_800_000).toISOString(),
    closed_at: null,
    ...over,
  };
}

for (const { level, path, button, after } of [
  { level: 'dangerous', path: 'confirm', button: 'Confirm the plan', after: { decision: 'none', confirmation: { method: 'page', at: new Date().toISOString() } } },
  { level: 'critical', path: 'apply', button: 'Apply the plan', after: { decision: 'none', state: 'applied', closed_at: new Date().toISOString() } },
] as const) {
  test(`agent plan: a ${level} plan takes the typed name and a reason to ${path}`, async ({ page }) => {
    await signInThroughOidc(page, 'e2e-admin@autotest.local');
    let sent: unknown;
    let plan = stubPlan(level);
    await page.route(`**/api/v2/admin/plans/${STUB_ID}`, (route) => route.fulfill({ json: plan }));
    await page.route(`**/api/v2/admin/plans/${STUB_ID}/${path}`, (route) => {
      sent = route.request().postDataJSON();
      plan = stubPlan(level, after);
      return route.fulfill({ json: plan });
    });
    await page.goto(`${BASE_URL}/admin/app/plans/${STUB_ID}`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('button', { name: button }).click();
    await expect(page.getByTestId('admin-dangerous-reach')).toContainText('3');
    await expect(page.getByTestId('admin-dangerous-confirm')).toBeDisabled();
    expect(sent).toBeUndefined();
    await confirmDangerousAction(page, 'example-1');
    await expect(page.getByTestId('agent-plan-decide')).toHaveCount(0);
    expect(sent).toEqual({ digest: 'a'.repeat(64), typed_name: 'example-1', reason_code: 'maintenance', reason: 'e2e journey' });
  });
}

test('agent plan: the secret of a step is entered on its page and never shown', async ({ page }) => {
  await signInThroughOidc(page, 'e2e-admin@autotest.local');
  const secret = 'e2e-slot-value';
  const slotUrl = `**/api/v2/admin/plans/${STUB_ID}/slots/0`;
  const empty = { step: 0, label: 'API key', filled: false, reference: false, takes_reference: true, fingerprint: '', changed_at: null as string | null };
  let slot = empty;
  let sent: unknown;
  await page.route(`**/api/v2/admin/plans/${STUB_ID}`, (route) =>
    route.fulfill({ json: stubPlan('critical', slot.filled ? { slots: [slot] } : { slots: [slot], state: 'pending_slots', decision: 'fill' }) }),
  );
  await page.route(slotUrl, (route) => {
    if (route.request().method() === 'PUT') {
      sent = route.request().postDataJSON();
      slot = { ...empty, filled: true, fingerprint: 'fp_0123456789abcdef', changed_at: new Date().toISOString() };
    }
    return route.fulfill({
      json: {
        plan_id: STUB_ID,
        state: slot.filled ? 'ready' : 'pending_slots',
        plan_summary: 'Add the provider example-1.',
        step_summary: 'Create the provider.',
        danger: 'critical',
        slot,
        open_slots: slot.filled ? [] : [0],
        expires_at: new Date(Date.now() + 1_800_000).toISOString(),
      },
    });
  });
  await page.goto(`${BASE_URL}/admin/app/plans/${STUB_ID}`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('agent-plan-decide')).toHaveCount(0);
  await page.getByTestId('agent-plan-slot-0').getByRole('link').click();
  await expect(page.getByTestId('agent-slot-value')).toHaveAttribute('type', 'password');
  await checkA11y(page);
  await page.getByTestId('agent-slot-value').fill(secret);
  await page.getByTestId('agent-slot-save').click();
  await expect(page.getByTestId('agent-slot-fingerprint')).toContainText('fp_0123456789abcdef');
  expect(sent).toEqual({ secret });
  expect(await page.content()).not.toContain(secret);
  await page.getByTestId('agent-slot-plan').click();
  await expect(page.getByTestId('agent-plan-decide')).toBeVisible();
});
