/**
 * Journey: back up a project with passwords and keys and restore it into another one (issue 3920)
 *
 * Against the real stack. The journey owns two scratch projects. In the first
 * it makes an agent, a skill and a secret; the platform setting that lets a
 * backup hold passwords and keys is switched on by the journey and put back as
 * it was at the end, also when a step fails.
 *
 *  - the backup is made with a passphrase and the category Passwords and keys,
 *    and its details name the secret category;
 *  - the file is downloaded and restored from file into the second project: the
 *    page asks for the passphrase only after the server says the file is
 *    encrypted, and a wrong passphrase is refused with the server's sentence;
 *  - with the right one the preview shows the objects, and the restore ends
 *    with the agent in the second project and the reconnect list naming the
 *    secret that came without a list of allowed hosts, and a toolkit that no
 *    agent uses is there too;
 *  - an ordinary member (the viewer persona) has no Backup and restore tab, and
 *    the address of the page leads back to General.
 *
 * Only the long journey holds the platform setting and the two projects, in a
 * describe of its own; the member test makes its own project and stands alone,
 * so one failure never hides the other (issue 539).
 */
import { test, expect, type APIRequestContext, type Browser, type BrowserContext, type Page } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { API_BASE } from '../../fixtures/api';
import { API_REASON_HEADERS } from '../../fixtures/dangerousAction';
import { ensureProjectSelected } from '../../fixtures/project';
import { createScratchProject, deleteScratchProject, type ScratchProject } from '../../fixtures/scratchProject';
import { signInThroughOidc } from '../../fixtures/session';

test.use({ storageState: STORAGE_STATE.admin });

const GLOBAL_ADMIN = 'e2e-global-admin@autotest.local';
const SECTION = `${API_BASE}/console/plugin_config_values/console/project_backups`;
const PAGE = `${BASE_URL}/app/settings/backup`;
const PASSPHRASE = 'e2e passphrase of the backup journey';
const WRONG = 'e2e a passphrase that is not it';
const AGENT = 'autotest_backup_agent';
const SKILL = 'autotest_backup_skill';
const SECRET = 'AUTOTEST_BACKUP_SECRET';
const TOOLKIT = 'autotest_backup_toolkit';

let source: ScratchProject | undefined;
let target: ScratchProject | undefined;
let platform: { readonly context: BrowserContext; readonly page: Page; readonly before: boolean } | undefined;

async function readAllowSecrets(page: Page): Promise<boolean> {
  const response = await page.request.get(SECTION);
  expect(response.status(), await response.text()).toBe(200);
  return (((await response.json()) as { values?: Record<string, unknown> }).values ?? {})['allow_secrets'] === true;
}

async function writeAllowSecrets(page: Page, on: boolean): Promise<void> {
  const saved = await page.request.put(SECTION, { headers: API_REASON_HEADERS, data: { values: { allow_secrets: on } } });
  expect(saved.status(), await saved.text()).toBe(200);
}

async function seedSource(request: APIRequestContext, project: ScratchProject): Promise<void> {
  const agent = await request.post(`${API_BASE}/elitea_core/applications/prompt_lib/${project.id}`, {
    data: {
      name: AGENT,
      description: 'autotest_ made by the backup journey',
      type: 'agent',
      versions: [{ name: 'base', agent_type: 'openai', instructions: 'You are a helpful assistant.', conversation_starters: [] }],
    },
  });
  expect(agent.ok(), `create agent: ${await agent.text()}`).toBe(true);
  const skill = await request.post(`${API_BASE}/elitea_core/skills/prompt_lib/${project.id}`, {
    data: { name: SKILL, description: 'autotest_ made by the backup journey', versions: [{ name: 'base', instructions: 'Answer in one sentence.' }] },
  });
  expect(skill.ok(), `create skill: ${await skill.text()}`).toBe(true);
  // A toolkit that no agent uses: it must come across too.
  const toolkit = await request.post(`${API_BASE}/elitea_core/tools/prompt_lib/${project.id}`, {
    data: { name: TOOLKIT, type: 'mcp', settings: { url: 'https://autotest.invalid/mcp', selected_tools: [] } },
  });
  expect(toolkit.ok(), `create toolkit: ${await toolkit.text()}`).toBe(true);
  const secret = await request.post(`${API_BASE}/secrets/secrets/default/${project.id}`, {
    data: { name: SECRET, value: `autotest${String(Date.now())}` },
  });
  expect(secret.status(), `create secret: ${await secret.text()}`).toBeLessThan(300);
}

async function openBackupPage(page: Page, project: ScratchProject): Promise<void> {
  await page.goto(PAGE);
  await ensureProjectSelected(page, project.name);
}

async function startPreviewWithPassphrase(page: Page, passphrase: string): Promise<void> {
  const restore = page.getByTestId('restore-dialog');
  await restore.getByTestId('backup-passphrase-input').fill(passphrase);
  await restore.getByTestId('restore-preview-button').click();
}

test.describe('the long journey, with the platform setting on', () => {
  test.beforeAll(async ({ browser }: { browser: Browser }) => {
    const context = await browser.newContext();
    const page = await context.newPage();
    await signInThroughOidc(page, GLOBAL_ADMIN);
    platform = { context, page, before: await readAllowSecrets(page) };
    await writeAllowSecrets(page, true);
    source = await createScratchProject('backup_source');
    target = await createScratchProject('backup_target');
  });

  test.afterAll(async () => {
    try {
      if (platform !== undefined) await writeAllowSecrets(platform.page, platform.before);
    } finally {
      await platform?.context.close();
      await deleteScratchProject(source);
      await deleteScratchProject(target);
    }
  });

  test('a project with an agent, a skill and a secret is backed up with a passphrase and restored into another project', async ({ page }) => {
    test.setTimeout(300_000);
    if (source === undefined || target === undefined) throw new Error('the scratch projects were not made');

    const options = await page.request.get(`${API_BASE}/projects/${source.id}/backup_options`);
    expect(options.ok(), await options.text()).toBe(true);
    const secrets = ((await options.json()) as { categories: { category: string; available: boolean; unavailable_reason?: string | null }[] }).categories.find(
      (entry) => entry.category === 'secrets',
    );
    // Not a skip: a journey that skips reads as a success. Passwords and keys must be on offer here once the setting is on.
    expect(secrets?.available, `passwords and keys must be offered on the e2e stack (reason: ${String(secrets?.unavailable_reason)})`).toBe(true);

    await seedSource(page.request, source);

    // The backup, with the category and the passphrase typed twice.
    await openBackupPage(page, source);
    await page.getByTestId('backup-create-button').click();
    const create = page.getByTestId('backup-create-dialog');
    await create.getByRole('checkbox', { name: 'Passwords and keys' }).check();
    await create.getByTestId('backup-passphrase-input').fill(PASSPHRASE);
    await create.getByTestId('backup-passphrase-confirm').fill(PASSPHRASE);
    await create.getByRole('button', { name: 'Start backup' }).click();
    await expect(create).toBeHidden({ timeout: 20_000 });
    const ready = page.locator('[data-testid^="backup-row-"][data-state="ready"]').first();
    await expect(ready).toBeVisible({ timeout: 120_000 });
    await ready.getByTestId('backup-action-details').click();
    await expect(page.getByTestId('backup-details-categories')).toContainText('Passwords and keys');
    await page.getByTestId('backup-details-dialog').getByRole('button', { name: 'Close' }).click();

    const download = page.waitForEvent('download');
    await ready.getByTestId('backup-action-download').click();
    const file = test.info().outputPath('project.elitea-backup');
    await (await download).saveAs(file);

    // The file goes up once. A wrong passphrase keeps it on the server, and the next try asks about the kept upload.
    const uploads: string[] = [];
    const asks: string[] = [];
    page.on('request', (request) => {
      if (request.method() !== 'POST') return;
      if (request.url().endsWith('/restore_previews')) uploads.push(request.url());
      if (/\/restore_previews\/[^/]+:preview$/.test(request.url())) asks.push(request.url());
    });

    // The second project reads the file: the passphrase is asked after the server says so.
    await openBackupPage(page, target);
    await page.getByTestId('backup-restore-button').click();
    const restore = page.getByTestId('restore-dialog');
    await restore.getByTestId('restore-file-input').setInputFiles(file);
    await restore.getByTestId('restore-preview-button').click();
    await expect(restore.getByTestId('backup-passphrase-input')).toBeVisible({ timeout: 60_000 });

    await startPreviewWithPassphrase(page, WRONG);
    await expect(restore.getByTestId('backup-fault')).toContainText('passphrase', { timeout: 60_000 });
    await expect(restore.getByTestId('restore-preview')).toBeHidden();

    await restore.getByTestId('backup-passphrase-input').fill('');
    await startPreviewWithPassphrase(page, PASSPHRASE);
    await expect(restore.getByTestId('restore-preview')).toBeVisible({ timeout: 60_000 });
    expect(uploads, 'the file is uploaded once').toHaveLength(1);
    expect(asks.length, 'the wrong and the right passphrase ask about the kept upload').toBe(2);
    await expect(restore.getByTestId('restore-objects')).toContainText('Secrets');
    // Passwords and keys is off in the preview by design: the person ticks it.
  await expect(restore.getByTestId('backup-category-secrets')).toContainText('In the file, not chosen');
  await restore.getByRole('checkbox', { name: 'Passwords and keys' }).check();
  await restore.getByRole('radio', { name: /This project/ }).check();
    await restore.getByTestId('restore-start').click();

    // The result: the agent is in the second project, and the secret came without allowed hosts.
    await expect(restore.getByTestId('restore-result')).toBeVisible({ timeout: 180_000 });
    await expect(restore.getByTestId('backup-reconnect-hosts-missing')).toContainText(SECRET);
    const agents = await page.request.get(`${API_BASE}/elitea_core/applications/prompt_lib/${target.id}`, { params: { limit: '100' } });
    expect(agents.ok(), await agents.text()).toBe(true);
    expect(await agents.text()).toContain(AGENT);
  const toolkits = await page.request.get(`${API_BASE}/elitea_core/tools/prompt_lib/${target.id}`, { params: { limit: '100' } });
  expect(toolkits.ok(), await toolkits.text()).toBe(true);
  expect(await toolkits.text(), 'a toolkit that no agent uses is in the target project').toContain(TOOLKIT);
  });
});

test('an ordinary member has no backup page: the tab is gone and the address leads back to General', async ({ browser }) => {
  test.setTimeout(120_000);
  const own = await createScratchProject('backup_member_view');
  const context = await browser.newContext({ storageState: STORAGE_STATE.viewer });
  try {
    const page = await context.newPage();
    await page.goto(PAGE);
    await ensureProjectSelected(page, own.name);
    // The drawer hides the tab for someone without project.backup.create, and the layout moves the address away from it.
    await expect(page).not.toHaveURL(/\/settings\/backup/, { timeout: 30_000 });
    await expect(page.getByText('Members', { exact: true }).first()).toBeVisible();
    await expect(page.getByText('Backup and restore', { exact: true })).toHaveCount(0);
    await expect(page.getByTestId('backup-create-button')).toHaveCount(0);
  } finally {
    await context.close();
    await deleteScratchProject(own);
  }
});
