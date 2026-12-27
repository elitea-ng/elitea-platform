/**
 * Journey: a critical plan is approved with a real fresh sign-in and applied by
 * its client (ADR-0064 section 5, issues 3836 and 3837).
 *
 * End to end with the mock identity provider of the stack: an MCP client plans a
 * provider (a critical plan), the person enters the key on the slot page, the
 * client's apply does nothing without an approval, the person approves on the
 * page with a real fresh sign-in at `/auth/oidc/fresh` (the mock shows its
 * Subject form and states the authentication time as now), the client applies
 * the plan with its own `apply_plan`, and the provider, its sealed key and its
 * price are read back.
 *
 * `critical_in_client` is off in the stack's seed for every other journey (the
 * console path of admin.agent-mcp-writes expects it), so the test turns it on
 * and, in a `finally`, off again, through the settings route. It plans while the
 * setting is on, so no other journey may plan then: the `agent-approval` project
 * of the Playwright config runs it alone, after the engine projects, and both
 * engine projects ignore it.
 */
import { randomBytes } from 'node:crypto';

import { test, expect } from '@playwright/test';

import { agentToken, callTool } from '../../fixtures/adminAgent';
import { API_BASE } from '../../fixtures/api';
import { API_REASON_HEADERS, confirmDangerousAction } from '../../fixtures/dangerousAction';
import { signInThroughOidc } from '../../fixtures/session';
import { BASE_URL } from '../../../playwright.config';

test.use({ storageState: { cookies: [], origins: [] } });

const GLOBAL_ADMIN = 'e2e-global-admin@autotest.local';
const OIDC_HOST = new RegExp(`oidc\\.localhost:${process.env['E2E_OIDC_PORT'] ?? '9400'}`);
const AGENTIC = `${API_BASE}/admin/plugin_config_values/administration/agentic_administration`;

test('agent plan approval: a real fresh sign-in approves, the client applies, the result is read back', async ({ page }) => {
  test.setTimeout(240_000);
  const run = randomBytes(4).toString('hex');
  const key = `sk-e2e-approval-${randomBytes(16).toString('hex')}`;
  const label = `e2e-approval-provider-${run}`;
  const model = `e2e-approval-model-${run}`;
  await signInThroughOidc(page, GLOBAL_ADMIN);
  const token = await agentToken(page);

  const setCriticalInClient = async (on: boolean): Promise<void> => {
    const saved = await page.request.put(AGENTIC, { headers: API_REASON_HEADERS, data: { values: { critical_in_client: on } } });
    expect(saved.status(), await saved.text()).toBe(200);
  };
  await setCriticalInClient(true);
  try {
    const planned = (
      await callTool(page, token, 'plan_add_llm_provider', {
        name: label,
        provider_type: 'open_ai',
        api_base: 'http://autotest.invalid/v1',
        models: [
          { title: model, name: model, kind: 'llm', context_window: 8192, max_output_tokens: 1024, input_price_per_1m_tokens: 1.25, output_price_per_1m_tokens: 2.5 },
        ],
      })
    ).result?.structuredContent ?? {};
    const planId = String(planned['plan_id']);
    expect(planned['level']).toBe('critical');
    const planUrl = `${BASE_URL}/admin/app/plans/${planId}`;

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
    await page.getByLabel('Subject').fill(GLOBAL_ADMIN);
    await page.getByRole('button', { name: 'Authorize', exact: true }).click();
    await page.waitForURL(`${planUrl}**`, { timeout: 20_000 });
    await expect(page.getByTestId('agent-plan-approval-signed-in')).toBeVisible({ timeout: 20_000 });
    await page.getByTestId('agent-plan-approval-complete').click();
    await expect(page.getByTestId('agent-plan-approval-approved')).toBeVisible({ timeout: 20_000 });

    // The client applies the plan with its own call.
    const applied = (await callTool(page, token, 'apply_plan', { plan_id: planId })).result;
    expect(applied?.isError, JSON.stringify(applied?.structuredContent)).toBeFalsy();
    expect(applied?.structuredContent?.['state']).toBe('applied');

    // Read back: the provider with a sealed key, the model, its prices.
    const providers = await page.request.get(`${API_BASE}/admin/gateway/providers`);
    const provider = ((await providers.json()) as { items: { elitea_title: string; secrets: { set: boolean; sealed: boolean }[] }[] }).items.find(
      (item) => item.elitea_title === label,
    );
    expect(provider?.secrets.some((secret) => secret.set && secret.sealed)).toBe(true);
    const priced = await page.request.get(`${API_BASE}/admin/gateway/models?limit=50&q=${encodeURIComponent(model)}`);
    const price = ((await priced.json()) as { items: { model_name: string; input_cost_per_1m_tokens: number | null }[] }).items.find(
      (item) => item.model_name === model,
    );
    expect(price?.input_cost_per_1m_tokens).toBeCloseTo(1.25, 2);
    await page.goto(planUrl, { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('agent-plan-state')).toHaveText('Applied', { timeout: 20_000 });
    expect(await page.content()).not.toContain(key);
  } finally {
    await setCriticalInClient(false);
  }
});
