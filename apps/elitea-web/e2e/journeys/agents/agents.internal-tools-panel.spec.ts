/**
 * The agent editor's Toolkits/internal-tools section — the one piece of
 * ELITEA-0141 ("Agent Detail Page - Configuration and Tabs") that no sibling
 * spec in this directory actually asserts.
 *
 * The rest of ELITEA-0141 is already covered elsewhere, and is NOT
 * re-asserted here:
 *  - the Information section (Agent ID / Version ID) —
 *    `agents.editor.spec.ts`'s "the agent editor shows an Information
 *    section…";
 *  - the Configuration/History tabs — `agents.run-history.spec.ts` drives
 *    `edit-application-tab-history` on the same `edit-application-editor-
 *    tabs` strip (`edit-application-tab-configuration` is its sibling, the
 *    default-selected tab);
 *  - the Instructions field carrying stored text —
 *    `agents.editor.spec.ts`'s "the editor shows the instructions the agent
 *    was stored with".
 *
 * What none of those touch: `features/agents/ui/ApplicationTools.tsx`'s own
 * "Show all" collapsing — a fresh agent shows only its first
 * `max(4, selectedCount)` internal tools sorted with enabled ones first, and
 * with none enabled that is exactly 4 of the (at least) 8 in
 * `INTERNAL_TOOLS_LIST`. One of the ELITEA-0141 names — Python sandbox
 * (`pyodide`) — sorts behind
 * that fold on a brand-new agent, so "Show all" has to be clicked before
 * they exist on screen at all.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { AUTOTEST_PREFIX, createAgent, deleteAgent } from '../../fixtures/api';

function uniqueName(stem: string): string {
  return `${AUTOTEST_PREFIX}internal-tools-${stem}-${String(Date.now()).slice(-7)}`;
}

/*
 * ELITEA-0141 (Toolkits-section half) — the section is visible with at
 * least the named switches (Python sandbox, Data Analysis; Smart Tools
 * Selection is gone, ADR-0073), each carrying its own real `role="switch"` control.
 */
/* onetest: ELITEA-0141 — the toolkits section shows Python sandbox and Data Analysis switches and no Smart Tools Selection */
test('J14c-tools: the toolkits section shows Python sandbox and Data Analysis switches and no Smart Tools Selection', async ({
  page,
  request,
}) => {
  const name = uniqueName('agent');
  const agent = await createAgent(request, name);
  try {
    await page.goto(`${BASE_URL}/app/agents/all/${agent.id}`);
    const panel = page.getByTestId('edit-application-configuration-tab-panel');
    await expect(panel).toBeVisible({ timeout: 20_000 });

    const toolkitsSection = panel.getByTestId('agent-toolkits-section');
    await expect(toolkitsSection).toBeVisible({ timeout: 20_000 });

    // Data Analysis sorts inside the default fold (index 2 of the
    // `INTERNAL_TOOLS_LIST` order); Python sandbox
    // does not — "Show all" must be clicked to reach it, and only if the
    // fold control exists at all (a build with fewer than 5 internal tools
    // would never render one).
    const showAll = toolkitsSection.getByRole('button', { name: /show all/i });
    if (await showAll.isVisible({ timeout: 5_000 }).catch(() => false)) {
      await showAll.click();
    }

    const dataAnalysis = toolkitsSection.getByTestId('internal-tool-data_analysis');
    const pythonSandbox = toolkitsSection.getByTestId('internal-tool-pyodide');
    const smartToolSelection = toolkitsSection.getByTestId('internal-tool-lazy_tools_mode');

    await expect(dataAnalysis, 'Data Analysis switch must be present').toBeVisible({ timeout: 10_000 });
    await expect(dataAnalysis).toContainText('Data Analysis');
    await expect(dataAnalysis.getByRole('switch')).toBeVisible();

    await expect(pythonSandbox, 'Python sandbox switch must be present').toBeVisible({ timeout: 10_000 });
    await expect(pythonSandbox).toContainText('Python sandbox');
    await expect(pythonSandbox.getByRole('switch')).toBeVisible();

    // ADR-0073: the module is gone; the platform sends a short list of tools by itself.
    await expect(smartToolSelection).toHaveCount(0);
  } finally {
    await deleteAgent(request, agent.id);
  }
});

/*
 * ADR-0073, story 4812 — Keep ready on a built-in module: the switch shows
 * about how many tokens it adds, and turning it on is saved with the version
 * and still on after a reload.
 */
test('J14d-tools: Keep ready of a module shows its cost and survives a reload', async ({ page, request }) => {
  const agent = await createAgent(request, uniqueName('keep-ready'));
  try {
    await page.goto(`${BASE_URL}/app/agents/all/${agent.id}`);
    const toolkitsSection = page.getByTestId('edit-application-configuration-tab-panel').getByTestId('agent-toolkits-section');
    await expect(toolkitsSection).toBeVisible({ timeout: 20_000 });

    // Attachments is in the default fold. Turn the module on, then Keep ready appears under it.
    await toolkitsSection.getByTestId('internal-tool-attachments').getByRole('switch').check();
    const keepReady = toolkitsSection.getByTestId('keep-ready-module-attachments');
    await expect(keepReady).toBeVisible({ timeout: 10_000 });
    await expect(keepReady.getByTestId('keep-ready-module-attachments-tokens')).toContainText(/about \d+ tokens/i);
    await keepReady.getByRole('switch').check();

    await page.getByRole('button', { name: /^save$/i }).click();
    await page.reload();
    const again = page
      .getByTestId('edit-application-configuration-tab-panel')
      .getByTestId('agent-toolkits-section')
      .getByTestId('keep-ready-module-attachments');
    await expect(again.getByRole('switch')).toBeChecked({ timeout: 20_000 });
  } finally {
    await deleteAgent(request, agent.id);
  }
});
