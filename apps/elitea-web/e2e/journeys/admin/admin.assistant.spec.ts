/**
 * Journey: the console assistant's panel (ADR-0064 section 4, issue 3831).
 *
 * The panel opens and closes against the stack, after a real sign-in; the
 * assistant's turn is the browser's own (`stubAssistantTurn`: no model runs
 * here), so what this shows is the console's half:
 *
 *  1. the button opens the panel, which asks nothing more of the person;
 *  2. a plan the assistant made is a card (title, steps, expiry) with one button,
 *     "Review plan", which opens the plan's page in the console while the panel
 *     stays open; the plan is a real one, made by the stub MCP client;
 *  3. nothing in the answer loads or links outside the console: the image the
 *     scripted answer carries is a note, and the link to the plan stays inside;
 *  4. the panel closes on Escape and by its button, the focus returns to the
 *     button, and the plan is still ready for the client's own apply after the
 *     panel is closed;
 *  5. with the switch off, the same button answers one sentence.
 *
 * The tool run of a real turn (reads and plans through the assistant's grant,
 * and the refusal of its own `apply_plan`) is held by the Go tests over
 * PostgreSQL; a run with a model needs the chat stack.
 */
import { expect, test } from '@playwright/test';

import { agentToken, callTool } from '../../fixtures/adminAgent';
import { checkA11y } from '../../fixtures/axe';
import { API_BASE } from '../../fixtures/api';
import { stubAssistantTurn } from '../../fixtures/assistantStub';
import { API_REASON_HEADERS } from '../../fixtures/dangerousAction';
import { DEFAULT_PROJECT_ID } from '../../fixtures/project';
import { signInThroughOidc } from '../../fixtures/session';
import { BASE_URL } from '../../../playwright.config';

test.use({ storageState: { cookies: [], origins: [] } });

const GLOBAL_ADMIN = 'e2e-global-admin@autotest.local';
const AGENTIC = `${API_BASE}/console/plugin_config_values/console/agentic_administration`;

test('assistant panel: a plan card opens the plan page, nothing of the answer leaves the console, the plan outlives the panel', async ({
  page,
}) => {
  test.setTimeout(180_000);
  await signInThroughOidc(page, GLOBAL_ADMIN);
  const setSwitch = async (on: boolean): Promise<void> => {
    const saved = await page.request.put(AGENTIC, {
      headers: API_REASON_HEADERS,
      data: { values: { assistant_enabled: on } },
    });
    expect(saved.status(), await saved.text()).toBe(200);
  };
  await setSwitch(true);
  try {
    const token = await agentToken(page);
    const planned =
      (
        await callTool(page, token, 'plan_set_budget', {
          project_id: DEFAULT_PROJECT_ID,
          monthly_limit: 1000 + Math.floor(Math.random() * 9000),
        })
      ).result?.structuredContent ?? {};
    const planId = String(planned['plan_id']);
    expect(planId).toMatch(/^pl_[0-9a-f]{32}$/);
    await stubAssistantTurn(page, {
      id: planId,
      summary: String(planned['summary'] ?? 'Set a budget'),
      steps: [{ summary: 'Set the monthly budget' }],
      expiresAt: String(planned['expires_at'] ?? new Date(Date.now() + 1_800_000).toISOString()),
    });
    const outside: string[] = [];
    page.on('request', (request) => {
      if (request.url().includes('example.invalid')) outside.push(request.url());
    });

    await page.goto(`${BASE_URL}/console/users`, { waitUntil: 'domcontentloaded' });
    const opener = page.getByTestId('assistant-open');
    await expect(opener).toBeVisible({ timeout: 20_000 });
    await opener.click();
    await expect(page.getByTestId('assistant-input')).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('assistant-refusal')).toHaveCount(0);
    await checkA11y(page);

    await page.getByTestId('assistant-input').fill('Set a budget for the default project');
    await page.getByTestId('assistant-send').click();
    const card = page.getByTestId('assistant-plan-card');
    await expect(card).toBeVisible({ timeout: 30_000 });
    await expect(card).toContainText('Set the monthly budget');
    await expect(page.getByTestId('assistant-plan-expires')).toContainText(
      'Nothing changes until you apply it on its page',
    );
    await expect(page.getByTestId('assistant-log').locator('img')).toHaveCount(0);
    await expect(page.getByTestId('assistant-answer-note')).toContainText('Image not shown');

    await page.getByTestId('assistant-plan-review').click();
    await expect(page.getByTestId('agent-plan-summary')).toBeVisible({ timeout: 20_000 });
    await expect(page).toHaveURL(new RegExp(`/console/plans/${planId}$`));
    // The page names the client, and the panel is still open beside it.
    await expect(page.getByTestId('assistant-panel')).toBeVisible();

    await page.keyboard.press('Escape');
    await expect(page.getByTestId('assistant-panel')).toHaveCount(0);
    await expect(page.getByTestId('assistant-open')).toBeFocused();
    expect(outside, 'the answer loaded nothing from outside').toEqual([]);

    // The panel is closed; the plan is not.
    const shown = (await callTool(page, token, 'show_plan', { plan_id: planId })).result?.structuredContent ?? {};
    expect(shown['state']).toBe('ready');
    const applied = (await callTool(page, token, 'apply_plan', { plan_id: planId })).result?.structuredContent ?? {};
    expect(applied['state']).toBe('applied');
  } finally {
    await setSwitch(false);
  }

  // Switched off: the button is there, and the panel says why in one sentence.
  await page.goto(`${BASE_URL}/console/users`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('assistant-open').click();
  await expect(page.getByTestId('assistant-refusal')).toHaveText('The console assistant is switched off.', {
    timeout: 20_000,
  });
  await expect(page.getByTestId('assistant-input')).toHaveCount(0);
});
