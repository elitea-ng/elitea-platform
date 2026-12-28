/**
 * Journey: a critical plan is approved with a real fresh sign-in and applied by
 * its client, for every built-in role that may plan it (ADR-0064 section 5,
 * story 3839).
 *
 * The other legs of the per-role journey (connect, list against the golden,
 * read, plan, plain apply, the dangerous plan confirmed in a form, an access
 * plan confirmed on its page, the critical plan applied in the console, the
 * refusals and the refusal burst) are protocol legs and run in the Go client
 * (`conformance/adminmcp`). This one is the browser's: the approval page and
 * the fresh sign-in at the mock identity provider. Which roles may plan a
 * provider is not written here: the Go client writes it
 * (`ADMIN_MCP_FULL_EVIDENCE`) from the endpoint's own plan entries golden, which
 * is made from the tool declarations, the action table and the built-in roles.
 *
 * `critical_in_client` is off in the stack's seed. The journey reads it first,
 * turns it on for its length and, after the last role, puts back what it read,
 * through the settings route. It plans while the setting is on, so no other
 * journey may plan then: the `agent-approval` project runs it alone, after the
 * engine projects, and both engine projects ignore it (one worker, no parallel
 * tests: the project's own setting, so the file is not serial). No wait on time: every
 * step waits on what the page or the server shows.
 */
import { randomBytes } from 'node:crypto';
import { existsSync, readFileSync } from 'node:fs';

import { test, expect, type Browser, type BrowserContext, type Page } from '@playwright/test';

import { ADMIN_PERSONAS } from '../../fixtures/adminPersonas';
import { agentToken, callTool } from '../../fixtures/adminAgent';
import { API_BASE } from '../../fixtures/api';
import { API_REASON_HEADERS, confirmDangerousAction } from '../../fixtures/dangerousAction';
import { signInThroughOidc } from '../../fixtures/session';
import { ADMIN_MCP_FULL_EVIDENCE, BASE_URL } from '../../../playwright.config';

test.use({ storageState: { cookies: [], origins: [] } });

const GLOBAL_ADMIN = 'e2e-global-admin@autotest.local';
const OIDC_HOST = new RegExp(`oidc\\.localhost:${process.env['E2E_OIDC_PORT'] ?? '9400'}`);
const AGENTIC = `${API_BASE}/console/plugin_config_values/console/agentic_administration`;

interface FullEvidence {
  readonly tool: string;
  readonly permission: string;
  readonly roles: readonly string[];
}

function readEvidence(): FullEvidence | undefined {
  if (!existsSync(ADMIN_MCP_FULL_EVIDENCE)) return undefined;
  return JSON.parse(readFileSync(ADMIN_MCP_FULL_EVIDENCE, 'utf8')) as FullEvidence;
}

const evidence = readEvidence();

/** The global administrator's own context, which holds the setting for the whole file. */
let settings: { readonly context: BrowserContext; readonly page: Page; readonly before: boolean } | undefined;

async function readCriticalInClient(page: Page): Promise<boolean> {
  const response = await page.request.get(AGENTIC);
  expect(response.status(), await response.text()).toBe(200);
  const values = ((await response.json()) as { values?: Record<string, unknown> }).values ?? {};
  return values['critical_in_client'] === true;
}

async function writeCriticalInClient(page: Page, on: boolean): Promise<void> {
  const saved = await page.request.put(AGENTIC, {
    headers: API_REASON_HEADERS,
    data: { values: { critical_in_client: on } },
  });
  expect(saved.status(), await saved.text()).toBe(200);
}

async function signedInContext(browser: Browser, email: string): Promise<{ context: BrowserContext; page: Page }> {
  const context = await browser.newContext();
  const page = await context.newPage();
  await signInThroughOidc(page, email);
  return { context, page };
}

test.beforeAll(async ({ browser }) => {
  const admin = await signedInContext(browser, GLOBAL_ADMIN);
  const before = await readCriticalInClient(admin.page);
  settings = { ...admin, before };
  await writeCriticalInClient(admin.page, true);
});

test.afterAll(async () => {
  if (settings === undefined) return;
  try {
    await writeCriticalInClient(settings.page, settings.before);
  } finally {
    await settings.context.close();
  }
});

test('the full journey names the roles that may plan a provider', () => {
  expect(
    evidence,
    `${ADMIN_MCP_FULL_EVIDENCE} is missing: run the conformance client first (TestAdminMCPFull with ELITEA_ADMINMCP_EVIDENCE)`,
  ).toBeTruthy();
  expect(evidence?.roles.length, 'no built-in role may plan a provider').toBeGreaterThan(0);
  for (const role of evidence?.roles ?? []) {
    expect(
      ADMIN_PERSONAS.some((persona) => persona.role === role),
      `${role} is not a persona of the stack`,
    ).toBe(true);
  }
});

for (const role of evidence?.roles ?? []) {
  const persona = ADMIN_PERSONAS.find((candidate) => candidate.role === role);
  if (persona === undefined) continue;

  test(`agent plan approval: ${role} approves with a fresh sign-in, the client applies, the result is read back`, async ({
    browser,
  }) => {
    test.setTimeout(240_000);
    const run = randomBytes(4).toString('hex');
    const key = `sk-e2e-full-${randomBytes(16).toString('hex')}`;
    const label = `e2e-full-provider-${role}-${run}`;
    const model = `e2e-full-model-${role}-${run}`;
    const { context, page } = await signedInContext(browser, persona.email);
    try {
      const token = await agentToken(page);
      const planned =
        (
          await callTool(page, token, 'plan_add_llm_provider', {
            name: label,
            provider_type: 'open_ai',
            api_base: 'http://autotest.invalid/v1',
            models: [
              {
                title: model,
                name: model,
                kind: 'llm',
                context_window: 8192,
                max_output_tokens: 1024,
                input_price_per_1m_tokens: 1.25,
                output_price_per_1m_tokens: 2.5,
              },
            ],
          })
        ).result?.structuredContent ?? {};
      const planId = String(planned['plan_id']);
      expect(planned['level'], `${role} planned a provider at another level`).toBe('critical');
      const planUrl = `${BASE_URL}/console/plans/${planId}`;

      // The key is entered on the slot page, which never shows it.
      await page.goto(`${planUrl}/slots/0`, { waitUntil: 'domcontentloaded' });
      await page.getByTestId('agent-slot-value').fill(key);
      await page.getByTestId('agent-slot-save').click();
      await expect(page.getByTestId('agent-slot-fingerprint')).toBeVisible({ timeout: 20_000 });
      await page.getByTestId('agent-slot-plan').click();
      await expect(page.getByTestId('agent-plan-approval-none')).toBeVisible({ timeout: 20_000 });

      // Without the approval the client's apply does not run the plan.
      const refused = (await callTool(page, token, 'apply_plan', { plan_id: planId })).result?.structuredContent ?? {};
      expect(refused['state'], 'a critical plan applied without an approval').not.toBe('applied');

      // The approval: the typed name, a reason, a real fresh sign-in at the mock provider.
      const target = (await page.getByTestId('agent-plan-target').innerText()).trim();
      await page.getByTestId('agent-plan-approval-open').click();
      await confirmDangerousAction(page, target);
      await page.waitForURL(OIDC_HOST, { timeout: 20_000 });
      await page.getByLabel('Subject').fill(persona.email);
      await page.getByRole('button', { name: 'Authorize', exact: true }).click();
      await page.waitForURL(`${planUrl}**`, { timeout: 20_000 });
      await expect(page.getByTestId('agent-plan-approval-signed-in')).toBeVisible({ timeout: 20_000 });
      await page.getByTestId('agent-plan-approval-complete').click();
      await expect(page.getByTestId('agent-plan-approval-approved')).toBeVisible({ timeout: 20_000 });

      // The client applies the plan with its own call.
      const applied = (await callTool(page, token, 'apply_plan', { plan_id: planId })).result;
      expect(applied?.isError, JSON.stringify(applied?.structuredContent)).toBeFalsy();
      expect(applied?.structuredContent?.['state']).toBe('applied');

      // Read back, as the global administrator: the provider with a sealed key, the model, its prices.
      if (settings === undefined) throw new Error('the global administrator context is not open');
      const reader = settings.page.request;
      const providers = await reader.get(`${API_BASE}/console/gateway/providers`);
      const provider = (
        (await providers.json()) as { items: { elitea_title: string; secrets: { set: boolean; sealed: boolean }[] }[] }
      ).items.find((item) => item.elitea_title === label);
      expect(provider?.secrets.some((secret) => secret.set && secret.sealed)).toBe(true);
      const priced = await reader.get(`${API_BASE}/console/gateway/models?limit=50&q=${encodeURIComponent(model)}`);
      const price = (
        (await priced.json()) as { items: { model_name: string; input_cost_per_1m_tokens: number | null }[] }
      ).items.find((item) => item.model_name === model);
      expect(price?.input_cost_per_1m_tokens).toBeCloseTo(1.25, 2);
      await page.goto(planUrl, { waitUntil: 'domcontentloaded' });
      await expect(page.getByTestId('agent-plan-state')).toHaveText('Applied', { timeout: 20_000 });
      expect(await page.content()).not.toContain(key);
    } finally {
      await context.close();
    }
  });
}
