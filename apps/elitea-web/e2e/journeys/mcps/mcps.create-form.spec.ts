/**
 * The Remote MCP create and edit form (triage bundle B3, 2026-12-17).
 *
 *  - #3950: Save with a name and no URL created the MCP and opened its page on
 *    a tool list that could never load. Save stays clickable on the empty form
 *    (#3777); the server now refuses the save and the form shows why under URL.
 *  - #3951: the form opened with Timeout and Cache TTL empty and both
 *    checkboxes unticked, while a save stored 300, 300, true and true.
 *  - #3953: Discard reverted the Form view but left the discarded edit in Raw
 *    Json, and the control was named Cancel.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { API_BASE, AUTOTEST_PREFIX, DEFAULT_PROJECT_ID } from '../../fixtures/api';

const TOOLKITS_URL = `${API_BASE}/elitea_core/tools/prompt_lib/${DEFAULT_PROJECT_ID}`;

/** What the form shows for `settings_validation.go`'s `missing_url`: the tool-list banner's sentence for the same condition (issue 3954). */
const MISSING_URL = 'This MCP has no server URL. Add the URL in the configuration and save.';

test.describe('Remote MCP create and edit form', () => {
  test('MCP05 (#3950): Save without a URL creates nothing and says why under URL', async ({ page }, testInfo) => {
    const name = `${AUTOTEST_PREFIX}mcp-no-url-${testInfo.project.name}`;
    await page.goto(`${BASE_URL}/app/mcps/create`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('button', { name: 'Remote MCP' }).click();

    // #3777: Save is offered on the form, the name is the only thing the page gates on.
    await page.getByRole('textbox', { name: /toolkit name/i }).fill(name);
    const save = page.getByRole('button', { name: /^Save$/ });
    await expect(save).toBeEnabled();
    const refused = page.waitForResponse((response) => response.request().method() === 'POST' && response.url().startsWith(TOOLKITS_URL));
    await save.click();
    expect((await refused).status()).toBe(400);

    await expect(page.getByText(MISSING_URL)).toBeVisible();
    await expect(page).toHaveURL(/\/app\/mcps\/create/);

    // Searched by name: a page of the whole list can miss a row once it grows.
    const list = await page.request.get(`${TOOLKITS_URL}?query=${encodeURIComponent(name)}`);
    expect(list.ok()).toBe(true);
    const rows = ((await list.json()) as { rows?: readonly { name?: string }[] }).rows ?? [];
    expect(rows.filter((row) => row.name === name)).toHaveLength(0);
  });

  test('MCP06 (#3951): a new Remote MCP shows the defaults a save stores', async ({ page }) => {
    await page.goto(`${BASE_URL}/app/mcps/create`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('button', { name: 'Remote MCP' }).click();

    await expect(page.getByRole('textbox', { name: /^Timeout/ })).toHaveValue('300');
    await expect(page.getByRole('textbox', { name: /^Cache TTL/ })).toHaveValue('300');
    await expect(page.getByRole('checkbox', { name: /Enable Caching/ })).toBeChecked();
    await expect(page.getByRole('checkbox', { name: /Verify TLS Certificates/ })).toBeChecked();
  });

  test('MCP07 (#3953): Discard reverts Raw Json as well as the Form view', async ({ page }, testInfo) => {
    const name = `${AUTOTEST_PREFIX}mcp-discard-${testInfo.project.name}`;
    const created = await page.request.post(TOOLKITS_URL, {
      data: { name, type: 'mcp', description: `${AUTOTEST_PREFIX}discard fixture`, settings: { url: 'https://example.invalid/mcp' } },
    });
    expect(created.status(), `seed MCP must be created; got ${(await created.text()).slice(0, 300)}`).toBe(201);
    const { id } = (await created.json()) as { id: string };

    try {
      await page.goto(`${BASE_URL}/app/mcps/all/${id}`, { waitUntil: 'domcontentloaded' });
      await page.getByRole('button', { name: 'Raw Json' }).click();
      const editor = page.locator('.cm-content');
      await expect(editor).toContainText(name);

      await editor.click();
      await page.keyboard.press('ControlOrMeta+a');
      await page.keyboard.insertText(JSON.stringify({ name: `${name}-ZZ`, settings: { url: 'https://example.invalid/mcp' }, type: 'mcp' }));
      await expect(editor).toContainText(`${name}-ZZ`);

      const discard = page.getByTestId('toolkit-cancel-button');
      await expect(discard).toHaveText('Discard');
      await discard.click();
      await page.getByRole('dialog').getByRole('button', { name: 'Discard' }).click();

      await expect(page.locator('.cm-content')).not.toContainText('-ZZ');
      await expect(page.locator('.cm-content')).toContainText(name);
      await expect(page.locator('.cm-content')).toContainText(`${AUTOTEST_PREFIX}discard fixture`);
    } finally {
      await page.request.delete(`${API_BASE}/elitea_core/tool/prompt_lib/${DEFAULT_PROJECT_ID}/${id}`);
    }
  });
});
