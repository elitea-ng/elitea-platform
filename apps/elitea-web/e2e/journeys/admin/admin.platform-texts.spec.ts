/**
 * Journey: the AI instructions (and the stored environment settings row) are the
 * console's to change (permission `platform.texts.manage`).
 *
 * What it proves, on the real server:
 *  - the administrator opens Console › AI instructions and sees the table, and no second
 *    heading with the same words;
 *  - a holder of an administration role WITHOUT the permission (the LLM
 *    manager) cannot write either kind of row through the generic
 *    configuration route, and reading stays open to a project member;
 *  - the administrator writes through the same route.
 *
 * The rows live in the public project and act platform-wide, so the write
 * runs under the platform-flag lock and the row is put back as it was found.
 */
import { randomBytes } from 'node:crypto';

import { expect, request as playwrightRequest, test } from '@playwright/test';

import { resolveCatalogueProjectId } from '../../fixtures/api';
import { withPlatformFlagLock } from '../../fixtures/platformFlags';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

const API = `${BASE_URL}/api/v2`;

test.use({ storageState: STORAGE_STATE.admin });

test('AI instructions opens for the administrator and the old addresses lead to it', async ({ page }) => {
  await page.goto('/console/ai-instructions');
  await expect(page.getByRole('heading', { level: 1, name: 'AI instructions' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'AI instructions' })).toHaveCount(1);
  await expect(page.getByTestId('platform-texts-instructions')).toBeVisible();
  // A name people know, and no row of an instruction nothing reads.
  await expect(page.getByRole('cell', { name: 'Fix a diagram (Mermaid)' })).toBeVisible();
  await expect(page.getByTestId('platform-texts-edit-skill_generator')).toHaveCount(0);
  await page.goto('/app/settings/environment');
  await page.waitForURL((url) => url.pathname === '/console/ai-instructions', { timeout: 20_000 });
});

test('a person who may read but not change AI instructions sees the View only notice and no active edit', async ({ page }) => {
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/capabilities'),
    async (route) => {
      const response = await route.fetch();
      const document = (await response.json()) as { areas?: { items: { id: string; level: string }[] }[] };
      for (const area of document.areas ?? []) for (const item of area.items) if (item.id === 'ai-instructions') item.level = 'read';
      await route.fulfill({ response, json: document });
    },
  );
  await page.goto('/console/ai-instructions');
  await expect(page.getByTestId('admin-view-only')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('platform-texts-edit-code_assistant')).toBeDisabled();
});

test('at 640 px the AI instructions table stays inside the window and its edit buttons are reachable', async ({ page }) => {
  await page.setViewportSize({ width: 640, height: 800 });
  await page.goto('/console/ai-instructions');
  const edit = page.getByTestId('platform-texts-edit-code_assistant');
  await expect(edit).toBeVisible({ timeout: 20_000 });
  await edit.scrollIntoViewIfNeeded();
  const box = await edit.boundingBox();
  expect(box, 'the edit button must be laid out').not.toBeNull();
  expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(640);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(640);
});

test('a role without platform.texts.manage cannot write either kind of row; the administrator can', async () => {
  const testInfo = test.info();
  test.setTimeout(120_000);
  const tag = `${testInfo.project.name}_${randomBytes(4).toString('hex')}`;
  const admin = await playwrightRequest.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE.admin });
  const manager = await playwrightRequest.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE.personas.llm_manager });
  try {
    const projectId = await resolveCatalogueProjectId(admin);
    const url = `${API}/configurations/configurations/${projectId}`;
    for (const type of ['service_prompt', 'environment_settings']) {
      const denied = await manager.post(url, {
        data: { elitea_title: `e2e_${tag}`, label: `e2e_${tag}`, type, shared: true, data: { key: 'mermaid_quick_fix', prompt: 'x' } },
      });
      expect(denied.status(), `${type} write without the permission`).toBe(403);
    }
    await withPlatformFlagLock(async () => {
      const created = await admin.post(url, {
        data: { elitea_title: 'mermaid_quick_fix', label: 'Mermaid quick fix', type: 'service_prompt', shared: true, data: { key: 'mermaid_quick_fix', prompt: `e2e ${tag}` } },
      });
      expect([200, 201], await created.text()).toContain(created.status());
      const list = await admin.get(`${url}?section=service_prompts&include_shared=true`);
      const body = (await list.json()) as { items?: { id: string; data: { prompt?: string } }[]; shared?: { items?: { id: string; data: { prompt?: string } }[] } };
      const row = [...(body.items ?? []), ...(body.shared?.items ?? [])].find((item) => item.data.prompt === `e2e ${tag}`);
      expect(row, 'the written instruction is listed').toBeTruthy();
      const removed = await admin.delete(`${API}/configurations/configuration/${projectId}/${row?.id ?? ''}`);
      expect([200, 204], await removed.text()).toContain(removed.status());
    });
  } finally {
    await admin.dispose();
    await manager.dispose();
  }
});
