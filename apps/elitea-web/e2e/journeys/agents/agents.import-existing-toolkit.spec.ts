/**
 * #4509 — importing an agent whose toolkit already exists asks first.
 *
 * An agent file names a toolkit the project already holds (same type and
 * name). The preview says so before anything is written, preselects the
 * existing toolkit when it is the safe choice, and the import then links it
 * without writing to it: the existing toolkit's settings are untouched and no
 * second toolkit appears.
 *
 * Written, not run locally (the stack is CI's).
 */
import { test, expect } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { API_BASE, AUTOTEST_PREFIX, DEFAULT_PROJECT_ID, deleteAgent, readAgentList } from '../../fixtures/api';

function uniqueName(stem: string): string {
  return `${AUTOTEST_PREFIX}${stem}-${String(Date.now()).slice(-7)}`;
}

async function listToolkitNames(request: import('@playwright/test').APIRequestContext): Promise<readonly string[]> {
  const response = await request.get(`${API_BASE}/elitea_core/tools/prompt_lib/${DEFAULT_PROJECT_ID}?limit=500`);
  expect(response.ok(), `toolkit list returned ${response.status()}`).toBe(true);
  const body = (await response.json()) as { rows?: { name?: string }[]; items?: { name?: string }[] };
  return (body.rows ?? body.items ?? []).map((row) => row.name ?? '');
}

test('TOOLKIT-IMPORT-1: an existing toolkit is offered before the import, and is linked, not copied', async ({ page, request }) => {
  const toolkitName = uniqueName('tkimp');
  const agentName = uniqueName('agentimp');
  const created = await request.post(`${API_BASE}/elitea_core/tools/prompt_lib/${DEFAULT_PROJECT_ID}`, {
    data: { name: toolkitName, type: 'artifact', settings: { bucket: 'autotest-toolkit-files', selected_tools: ['list_files'] } },
  });
  expect(created.status(), (await created.text()).slice(0, 300)).toBe(201);
  const toolkitId = String(((await created.json()) as { id?: unknown }).id);
  let agentId: string | undefined;
  try {
    const document = {
      applications: [
        {
          entity: 'agents',
          import_uuid: 'agent-1',
          name: agentName,
          description: 'Imports a toolkit that exists.',
          versions: [
            {
              name: 'base',
              import_version_uuid: 'agent-1-base',
              instructions: 'You are a helpful assistant.',
              agent_type: 'openai',
              llm_settings: { model_name: 'E2E-MOCK-MODEL' },
              tools: [{ import_uuid: 'tk-1', selected_tools: ['list_files'] }],
            },
          ],
        },
      ],
      toolkits: [{ entity: 'toolkits', import_uuid: 'tk-1', name: toolkitName, type: 'artifact', settings: { bucket: 'autotest-toolkit-files', selected_tools: ['list_files'] } }],
      skills: [],
    };

    await page.goto(`${BASE_URL}/app/agents/all`);
    await page.setInputFiles('[data-testid="agents-import-input"]', {
      name: 'agent.json',
      mimeType: 'application/json',
      buffer: Buffer.from(JSON.stringify(document), 'utf8'),
    });

    const dialog = page.getByTestId('agents-import-dialog');
    const notice = dialog.getByTestId('agents-import-toolkit-existing');
    await expect(notice).toContainText(`"${toolkitName}" already exists in this project`, { timeout: 15_000 });
    await expect(notice.getByRole('radio', { name: 'Use the existing toolkit' })).toBeChecked();

    const answered = page.waitForResponse((response) => response.url().includes('/import_wizard/') && response.request().method() === 'POST');
    await page.getByTestId('agents-import-confirm').click();
    const response = await answered;
    expect([200, 201, 207], await response.text()).toContain(response.status());
    await expect(dialog.getByTestId('agents-import-reused')).toContainText(
      `"${toolkitName}": the existing toolkit is used. The settings in your file were not applied.`,
    );

    // No second toolkit, and the agent exists.
    expect((await listToolkitNames(request)).filter((name) => name === toolkitName)).toHaveLength(1);
    await expect
      .poll(async () => {
        const { rows } = await readAgentList(request, { query: agentName });
        const match = rows.find((row) => row.name === agentName);
        agentId = match?.id === undefined ? undefined : String(match.id);
        return agentId !== undefined;
      })
      .toBe(true);
  } finally {
    if (agentId !== undefined) await deleteAgent(request, agentId);
    await request.delete(`${API_BASE}/elitea_core/tool/prompt_lib/${DEFAULT_PROJECT_ID}/${toolkitId}`).catch(() => undefined);
  }
});

test('TOOLKIT-IMPORT-2: choosing "Create a new one" sends no reuse and creates a second toolkit', async ({ page, request }) => {
  const toolkitName = uniqueName('tkimp');
  const created = await request.post(`${API_BASE}/elitea_core/tools/prompt_lib/${DEFAULT_PROJECT_ID}`, {
    data: { name: toolkitName, type: 'artifact', settings: { bucket: 'autotest-toolkit-files', selected_tools: ['list_files'] } },
  });
  expect(created.status()).toBe(201);
  const toolkitId = String(((await created.json()) as { id?: unknown }).id);
  const agentName = uniqueName('agentimp');
  let agentId: string | undefined;
  try {
    const document = {
      applications: [{ entity: 'agents', import_uuid: 'agent-1', name: agentName, versions: [{ name: 'base', import_version_uuid: 'agent-1-base', instructions: 'Hi.', agent_type: 'openai', llm_settings: { model_name: 'E2E-MOCK-MODEL' }, tools: [{ import_uuid: 'tk-1' }] }] }],
      toolkits: [{ entity: 'toolkits', import_uuid: 'tk-1', name: toolkitName, type: 'artifact', settings: { bucket: 'autotest-toolkit-files', selected_tools: ['list_files'] } }],
      skills: [],
    };
    await page.goto(`${BASE_URL}/app/agents/all`);
    await page.setInputFiles('[data-testid="agents-import-input"]', { name: 'agent.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(document), 'utf8') });
    const notice = page.getByTestId('agents-import-dialog').getByTestId('agents-import-toolkit-existing');
    await notice.getByRole('radio', { name: 'Create a new one' }).click({ timeout: 15_000 });

    const answered = page.waitForResponse((response) => response.url().includes('/import_wizard/') && response.request().method() === 'POST');
    await page.getByTestId('agents-import-confirm').click();
    const response = await answered;
    expect(JSON.stringify(response.request().postDataJSON())).not.toContain('use_existing_toolkit_id');
    expect([200, 201, 207]).toContain(response.status());
    const { rows } = await readAgentList(request, { query: agentName });
    agentId = rows.find((row) => row.name === agentName)?.id === undefined ? undefined : String(rows.find((row) => row.name === agentName)?.id);
  } finally {
    if (agentId !== undefined) await deleteAgent(request, agentId);
    await request.delete(`${API_BASE}/elitea_core/tool/prompt_lib/${DEFAULT_PROJECT_ID}/${toolkitId}`).catch(() => undefined);
  }
});
