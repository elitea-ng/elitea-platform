/**
 * #4508 — importing a skill whose name the project already holds asks first.
 *
 * The journey a person takes: a skill exists, they import a file with the same
 * name, the dialog opens in its conflict state (not a silent reuse), Replace
 * overwrites the skill in place and saves the old text as a version, and the
 * duplicate path writes a second skill under the next free name. Both end on
 * the skill's own page, with the real names in the toast.
 *
 * Written, not run locally (the stack is CI's).
 */
import { test, expect } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { API_BASE, AUTOTEST_PREFIX, DEFAULT_PROJECT_ID } from '../../fixtures/api';

import type { APIRequestContext } from '@playwright/test';

/** An imported skill's name takes lowercase letters, digits and single hyphens, so the prefix's underscore becomes a hyphen. */
function uniqueName(stem: string): string {
  return `${AUTOTEST_PREFIX.replaceAll('_', '-')}${stem}-${String(Date.now()).slice(-7)}`;
}

async function createSkill(request: APIRequestContext, name: string): Promise<string> {
  const response = await request.post(`${API_BASE}/elitea_core/skills/prompt_lib/${DEFAULT_PROJECT_ID}`, {
    data: { name, description: 'The skill the import meets.', versions: [{ name: 'base', instructions: 'Old instructions.', tags: [] }] },
  });
  expect(response.status(), (await response.text()).slice(0, 300)).toBe(201);
  return String(((await response.json()) as { id?: unknown }).id);
}

async function deleteSkill(request: APIRequestContext, id: string | undefined): Promise<void> {
  if (id === undefined) return;
  await request.delete(`${API_BASE}/elitea_core/skill/prompt_lib/${DEFAULT_PROJECT_ID}/${id}`).catch(() => undefined);
}

function skillFile(name: string, instructions: string): { name: string; mimeType: string; buffer: Buffer } {
  return {
    name: 'skill.md',
    mimeType: 'text/markdown',
    buffer: Buffer.from(`---\nname: ${name}\ndescription: The skill the import brings.\n---\n${instructions}\n`, 'utf8'),
  };
}

test('SKILL-IMPORT-1: a taken name opens the conflict state, Replace overwrites in place and keeps the old text as a version', async ({ page, request }) => {
  const name = uniqueName('skillimp');
  const id = await createSkill(request, name);
  try {
    await page.goto(`${BASE_URL}/app/skills/all`);
    await page.getByTestId('skill-import-input').setInputFiles(skillFile(name, 'New instructions.'));

    const dialog = page.getByRole('alertdialog');
    await expect(dialog).toBeVisible({ timeout: 15_000 });
    await expect(dialog.getByTestId('skill-import-conflict')).toContainText(`A skill named "${name}" already exists`);
    await expect(dialog).toContainText('The current version is saved, and you can restore it from Versions.');
    // Focus starts on the safe choice.
    await expect(dialog.getByTestId('skill-import-cancel')).toBeFocused();

    const answered = page.waitForResponse((response) => response.url().includes('/skill_import/') && response.request().method() === 'POST');
    await dialog.getByTestId('skill-import-replace').click();
    expect((await answered).status()).toBe(200);

    // The same skill, on its own page, with the sentence the import left.
    await page.waitForURL(new RegExp(`/skills/all/${id}`), { timeout: 15_000 });
    await expect(page.getByTestId('skill-import-notice')).toContainText(`Replaced "${name}". The old version is saved as before-import-`);
    await expect(page.getByTestId('skill-instructions-input')).toContainText('New instructions.', { timeout: 15_000 });
  } finally {
    await deleteSkill(request, id);
  }
});

test('SKILL-IMPORT-2: the duplicate path writes a second skill under the next free name and leaves the first alone', async ({ page, request }) => {
  const name = uniqueName('skillimp');
  const id = await createSkill(request, name);
  let duplicateId: string | undefined;
  try {
    await page.goto(`${BASE_URL}/app/skills/all`);
    await page.getByTestId('skill-import-input').setInputFiles(skillFile(name, 'Another text.'));
    const dialog = page.getByRole('alertdialog');
    await expect(dialog.getByTestId('skill-import-duplicate')).toHaveText(`Create duplicate as "${name}-2"`, { timeout: 15_000 });

    const answered = page.waitForResponse((response) => response.url().includes('/skill_import/') && response.request().method() === 'POST');
    await dialog.getByTestId('skill-import-duplicate').click();
    const response = await answered;
    expect(response.status()).toBe(201);
    duplicateId = String(((await response.json()) as { id?: unknown }).id);

    await expect(page.getByTestId('skill-import-notice')).toContainText(`Created the duplicate "${name}-2".`, { timeout: 15_000 });
    expect(duplicateId).not.toBe(id);
  } finally {
    await deleteSkill(request, duplicateId);
    await deleteSkill(request, id);
  }
});

test('SKILL-IMPORT-3: Cancel writes nothing', async ({ page, request }) => {
  const name = uniqueName('skillimp');
  const id = await createSkill(request, name);
  let wrote = false;
  page.on('request', (call) => {
    if (call.url().includes('/skill_import/') && call.method() === 'POST') wrote = true;
  });
  try {
    await page.goto(`${BASE_URL}/app/skills/all`);
    await page.getByTestId('skill-import-input').setInputFiles(skillFile(name, 'Never written.'));
    await page.getByRole('alertdialog').getByTestId('skill-import-cancel').click();
    await expect(page.getByRole('alertdialog')).toBeHidden();
    expect(wrote, 'Cancel must not post the import').toBe(false);
  } finally {
    await deleteSkill(request, id);
  }
});
