/**
 * Issues 2930 and 2928: pipeline YAML from the legacy platform is converted
 * when it is imported and when it is pasted.
 *
 * The legacy runtime accepted node ids such as `LLM 1` and ran them under
 * their cleaned name (`LLM1`). The native compiler refuses such an id, so a
 * legacy export used to fail on import and a pasted document could not be
 * saved. The converter renames each invalid id to the cleaned name, rewrites
 * every reference to it and fills a missing `entry_point`, and the user sees
 * that summary before anything is written.
 *
 * Each test asserts on the backend: the stored `instructions` must carry the
 * converted ids, which no screen state can fake. Validation is the editor's
 * own admission check: the canvas renders the converted node with no
 * admission issues.
 */
import { test, expect, type Page } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { AUTOTEST_PREFIX, DEFAULT_PROJECT_ID, deleteAgent, readAgentList } from '../../fixtures/api';
import {
  COMPILER_LEGAL_NODE_ID,
  createPipelineThroughApi,
  parseStoredGraph,
  readStoredPipelineVersion,
  resolveLatestPipelineVersionId,
  storedNodeIds,
} from '../../fixtures/pipelines';

/** A legacy document: an id with a space, and no entry point. */
const LEGACY_YAML = `state:
  input: str
  messages: list
  summary: str
nodes:
  - id: LLM 1
    type: llm
    input: [messages]
    output: [summary]
    transition: END
`;

const VERSION_PUT = '/version/prompt_lib/';

const createdIds: string[] = [];

test.afterEach(async ({ page }) => {
  while (createdIds.length > 0) {
    const id = createdIds.pop();
    if (id !== undefined) await deleteAgent(page.request, id);
  }
});

function uniqueName(tag: string): string {
  return `${AUTOTEST_PREFIX}${tag}-${Date.now()}-legacyyaml`;
}

async function storedInstructions(page: Page, applicationId: string): Promise<string> {
  const versionId = await resolveLatestPipelineVersionId(page.request, DEFAULT_PROJECT_ID, applicationId);
  const stored = await readStoredPipelineVersion(page.request, DEFAULT_PROJECT_ID, applicationId, versionId);
  return stored.instructions;
}

/** The stored graph is the converted one: legal ids, and an entry point on the first node. */
function expectConverted(instructions: string): void {
  const graph = parseStoredGraph(instructions);
  const ids = storedNodeIds(graph);
  expect(ids).toEqual(['LLM1']);
  for (const id of ids) expect(id).toMatch(COMPILER_LEGAL_NODE_ID);
  expect(graph.entry_point).toBe('LLM1');
}

/** Open the editor and check the converted node renders and passes the editor's admission check. */
async function expectValidInEditor(page: Page, applicationId: string): Promise<void> {
  await page.goto(`${BASE_URL}/app/pipelines/latest/${applicationId}`);
  const card = page.locator('.react-flow__node[data-id="LLM1"]');
  await expect(card).toBeVisible({ timeout: 20_000 });
  await card.click();
  const panel = page.locator('[data-testid="pipeline-node-panel"][data-node-id="LLM1"]');
  await expect(panel).toBeVisible({ timeout: 10_000 });
  await expect(panel.getByTestId('node-admission-issues')).toHaveCount(0);
}

test('legacy import: the preview names the conversion, and the converted pipeline is stored and valid', async ({ page }) => {
  test.slow();
  const name = uniqueName('import');
  const exportFile = {
    ok: true,
    applications: [
      {
        entity: 'pipelines',
        import_uuid: `${name}-uuid`,
        name,
        description: `${AUTOTEST_PREFIX}legacy pipeline import`,
        versions: [
          {
            name: 'base',
            import_version_uuid: `${name}-version-uuid`,
            agent_type: 'pipeline',
            instructions: LEGACY_YAML,
            llm_settings: { model_name: 'E2E-MOCK-MODEL' },
            meta: {},
            tools: [],
            variables: [],
            conversation_starters: [],
          },
        ],
      },
    ],
    toolkits: [],
    skills: [],
  };

  await page.goto(`${BASE_URL}/app/pipelines/my`);
  await page.getByTestId('pipelines-import-input').setInputFiles({
    name: 'legacy-pipeline.json',
    mimeType: 'application/json',
    buffer: Buffer.from(JSON.stringify(exportFile)),
  });

  const notice = page.getByTestId('pipelines-import-legacy');
  await expect(notice).toBeVisible({ timeout: 10_000 });
  await expect(notice).toContainText('Node "LLM 1" is now "LLM1"');
  await expect(notice).toContainText('it now starts at the first node, "LLM1"');

  await page.getByTestId('pipelines-import-confirm').click();

  let applicationId: string | undefined;
  await expect
    .poll(
      async () => {
        const { rows } = await readAgentList(page.request, { query: name, agentsType: 'pipeline' });
        const match = rows.find((row) => row.name === name);
        applicationId = match?.id !== undefined ? String(match.id) : undefined;
        return applicationId !== undefined;
      },
      { timeout: 20_000 },
    )
    .toBe(true);
  createdIds.push(applicationId as string);

  expectConverted(await storedInstructions(page, applicationId as string));
  await expectValidInEditor(page, applicationId as string);
});

test('legacy paste: the editor converts pasted YAML, shows the summary, and saves the converted pipeline', async ({ page }) => {
  test.slow();
  const created = await createPipelineThroughApi(page.request, uniqueName('paste'));
  createdIds.push(created.id);

  await page.goto(`${BASE_URL}/app/pipelines/latest/${created.id}`);
  await page.getByRole('button', { name: 'YAML', exact: true }).click();
  const editor = page.locator('.cm-content');
  await expect(editor).toBeVisible({ timeout: 15_000 });
  await editor.click();
  await page.keyboard.press('ControlOrMeta+a');

  // A real paste event: the converter runs on pastes only, never on typing.
  await editor.evaluate((element, text) => {
    const data = new DataTransfer();
    data.setData('text/plain', text);
    element.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
  }, LEGACY_YAML);

  const notice = page.getByTestId('pipeline-yaml-legacy-notice');
  await expect(notice).toBeVisible({ timeout: 10_000 });
  await expect(notice).toContainText('Node "LLM 1" is now "LLM1"');
  await expect(page.getByTestId('pipeline-yaml-legacy-undo')).toBeVisible();
  await expect(editor).toContainText('entry_point: LLM1');

  const saved = page.waitForResponse(
    (response) => response.request().method() === 'PUT' && response.url().includes(VERSION_PUT) && response.status() < 400,
    { timeout: 30_000 },
  );
  const save = page.getByTestId('pipeline-save-button');
  await expect(save).toBeEnabled({ timeout: 10_000 });
  await save.click();
  await saved;

  expectConverted(await storedInstructions(page, created.id));
  await expectValidInEditor(page, created.id);
});
