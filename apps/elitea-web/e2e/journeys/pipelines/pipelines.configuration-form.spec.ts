/**
 * The pipeline editor's CONFIGURATION FORM — the left pane of
 * `/app/pipelines/{tab}/{id}`.
 *
 * ── The gap this closes ──────────────────────────────────────────────────
 *
 * Until this unit the pane rendered a notice: "Configuration form is not
 * available yet." A pipeline's name, description, tags, welcome message and
 * chat starters could be set once, on the create form, and never edited
 * again. The form is real now, and this journey is the proof that its fields
 * survive a round trip through the backend rather than through the page's own
 * component state.
 *
 * ── Why every assertion is a RELOAD, not a screen read ───────────────────
 *
 * The form keeps its own copies of every field (`useEditPipelineVersionFields`
 * for the version-level ones, react-hook-form for name/description). Reading
 * the input back after Save would prove only that the page kept what the user
 * typed — which it did before this change too, all the way up to the point
 * where Save discarded it. So each field below is asserted TWICE and neither
 * time off the pre-save screen: once against what the server stored (the
 * version GET and the application GET, read through `page.request` so the
 * browser's cookies apply), and once against the freshly reloaded editor.
 *
 * ── Why name/description need the application read ───────────────────────
 *
 * They are APPLICATION-level columns, written only by
 * `PUT /elitea_core/application/prompt_lib/{projectId}/{applicationId}` — a
 * SECOND call the version PUT knows nothing about. The page used to issue the
 * version PUT alone, so a rename answered 200 and vanished. Reading the
 * application row back is the only assertion that can tell those two apart.
 */
import { expect, test, type Page } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { AUTOTEST_PREFIX } from '../../fixtures/api';
import { createPipelineThroughApi, readStoredPipelineVersion } from '../../fixtures/pipelines';

/** The create POST carries the project id; nothing here assumes project 1 (the chat persona owns its own — #290). */
const APPLICATIONS_RE = /\/elitea_core\/applications\/prompt_lib\/([0-9a-f-]{36})/;

interface CreatedPipeline {
  readonly projectId: string;
  readonly pipelineId: string;
  readonly versionId: string;
}

const created: CreatedPipeline[] = [];

test.afterEach(async ({ page }) => {
  while (created.length > 0) {
    const pipeline = created.pop();
    if (pipeline === undefined) continue;
    await page.request.delete(
      `${BASE_URL}/api/v2/elitea_core/application/prompt_lib/${pipeline.projectId}/${pipeline.pipelineId}`,
    );
  }
});

/** Create a pipeline through its own form and read the ids off the RESPONSE — same shape `pipelines.graph-authoring.spec.ts` establishes. */
async function createPipeline(page: Page, name: string): Promise<CreatedPipeline> {
  const response = page.waitForResponse(
    request => APPLICATIONS_RE.test(new URL(request.url()).pathname) && request.request().method() === 'POST',
    { timeout: 30_000 },
  );
  await page.goto(`${BASE_URL}/app/pipelines/create`);
  await expect(page.getByTestId('agent-name-input')).toBeVisible({ timeout: 30_000 });
  await page.getByTestId('agent-name-input').fill(name);
  await page.getByTestId('agent-description-input').fill(`${name} description`);
  await expect(page.getByTestId('pipeline-save-button')).toBeEnabled({ timeout: 10_000 });
  await page.getByTestId('pipeline-save-button').click();

  const resolved = await response;
  expect(resolved.status(), `the pipeline must be created: ${(await resolved.text()).slice(0, 300)}`).toBe(201);
  const body = (await resolved.json()) as { id?: string; version_details?: { id?: string } };
  const pipeline: CreatedPipeline = {
    projectId: APPLICATIONS_RE.exec(new URL(resolved.url()).pathname)?.[1] ?? '',
    pipelineId: String(body.id ?? ''),
    versionId: String(body.version_details?.id ?? ''),
  };
  expect(pipeline.projectId, 'the pipeline must belong to a project').not.toBe('');
  expect(pipeline.pipelineId, 'the created pipeline must carry an id').toMatch(/^[0-9a-f-]{36}$/);
  expect(pipeline.versionId, 'the created pipeline must carry a version').not.toBe('');
  created.push(pipeline);
  // Let the save's own SPA navigation to the editor settle. A `page.goto` issued
  // while its lazy route chunk is in flight is the WebKit unload race that
  // `shared/lib/chunk-load-guard.ts` describes: the chunk import fails, and the
  // goto hung for the whole 90 s budget behind "Importing a module script failed."
  await page.waitForURL(new RegExp(`/app/pipelines/[^/]+/${pipeline.pipelineId}(\\?|$)`), { timeout: 30_000 });
  await expect(page.getByTestId('edit-pipeline-configuration-panel')).toBeVisible({ timeout: 30_000 });
  return pipeline;
}

/** The application row itself — where `name`/`description` live. */
async function readStoredApplication(page: Page, pipeline: CreatedPipeline): Promise<{ name: string; description: string }> {
  const url = `${BASE_URL}/api/v2/elitea_core/application/prompt_lib/${pipeline.projectId}/${pipeline.pipelineId}`;
  const resp = await page.request.get(url);
  expect(resp.ok(), `GET ${url} -> ${resp.status()} ${(await resp.text()).slice(0, 300)}`).toBe(true);
  const body = (await resp.json()) as { name?: unknown; description?: unknown };
  return {
    name: typeof body.name === 'string' ? body.name : '',
    description: typeof body.description === 'string' ? body.description : '',
  };
}

/** Open the editor and wait for the configuration form to be on screen and populated. */
async function openConfigurationForm(page: Page, pipeline: CreatedPipeline): Promise<void> {
  // `domcontentloaded`, not `load`: the panel below is the readiness signal. On a webkit leg
  // `load` once never fired (a straggling subresource) and the goto ate the whole 90 s budget.
  await page.goto(`${BASE_URL}/app/pipelines/latest/${pipeline.pipelineId}`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('edit-pipeline-configuration-panel')).toBeVisible({ timeout: 30_000 });
  // Populated, not merely mounted: the detail fetch resolves after the first
  // render, and typing into a field the page is about to re-seed loses the
  // edit for a reason that has nothing to do with saving.
  await expect(page.getByTestId('agent-name-input')).not.toHaveValue('', { timeout: 30_000 });
}

test.describe('pipeline configuration form', () => {
  test('every field the form owns survives a save and a reload', async ({ page }) => {
    // test.slow() (90 s, as the other create-edit-save-reload journeys in this
    // folder): on a webkit CI leg with four workers this journey measured
    // 30-35 s with no single slow call (every API read < 0.3 s), so the
    // default 30 s budget cut it off mid-reload and it read as a hang.
    test.slow();
    const name = `${AUTOTEST_PREFIX}cfg-form`;
    const pipeline = await createPipeline(page, name);
    await openConfigurationForm(page, pipeline);

    const renamed = `${name}-renamed`;
    await page.getByTestId('agent-name-input').fill(renamed);
    await page.getByTestId('agent-description-input').fill('Edited from the configuration form');
    await page.getByTestId('agent-welcome-message-input').fill('Welcome to this pipeline');

    const versionPut = page.waitForResponse(
      response =>
        /\/elitea_core\/version\/prompt_lib\/[0-9a-f-]{36}\/[0-9a-f-]{36}\/[0-9a-f-]{36}/.test(new URL(response.url()).pathname) &&
        response.request().method() === 'PUT',
      { timeout: 30_000 },
    );
    const applicationPut = page.waitForResponse(
      response =>
        /\/elitea_core\/application\/prompt_lib\/[0-9a-f-]{36}\/[0-9a-f-]{36}$/.test(new URL(response.url()).pathname) &&
        response.request().method() === 'PUT',
      { timeout: 30_000 },
    );
    await page.getByTestId('pipeline-save-button').click();

    // BOTH calls, not one. The version PUT alone was the whole defect.
    expect((await versionPut).status(), 'the version PUT must succeed').toBeLessThan(300);
    expect((await applicationPut).status(), 'the application PUT must fire and succeed').toBeLessThan(300);

    // 1. What the SERVER stored.
    const application = await readStoredApplication(page, pipeline);
    expect(application.name, 'a rename must reach the applications row').toBe(renamed);
    expect(application.description).toBe('Edited from the configuration form');

    const version = await readStoredPipelineVersion(page.request, pipeline.projectId, pipeline.pipelineId, pipeline.versionId);
    expect(version.welcomeMessage, 'the welcome message must reach application_versions').toBe('Welcome to this pipeline');
    // The executor is pinned on every write: an empty `agent_type` is
    // substituted with the literal `"openai"` by `insertVersion`.
    expect(version.agentType).toBe('pipeline');

    // 2. What the RELOADED editor shows — the page's own state is gone by now.
    await openConfigurationForm(page, pipeline);
    await expect(page.getByTestId('agent-name-input')).toHaveValue(renamed);
    await expect(page.getByTestId('agent-description-input')).toHaveValue('Edited from the configuration form');
    await expect(page.getByTestId('agent-welcome-message-input')).toHaveValue('Welcome to this pipeline');
  });

  /**
   * The Information panel is read-only and needs no save — but it was one of
   * the components this repository had built, unit-tested and mounted
   * NOWHERE, so "it renders on the real route" is the only claim that has
   * ever been checked.
   */
  /*
   * Ported BY USE CASE from the legacy public suite
   * (`qa/elitea-testing-public/automation/tests/ui/pipelines/
   * test_pipeline_management.py::TestEditPipeline::
   * test_pipeline_detail_page_loads`) — "navigate to a pipeline's detail page
   * and verify the form fields match the API data".
   *
   * It lands here rather than in a file of its own because it is the COLD
   * half of the round trip the test above owns. That one creates through the
   * form and then edits, so every value it reads back has been through this
   * page's own state at least once; a page that never re-read the server
   * would still pass it as long as it kept what the user typed. This one
   * creates the pipeline over the API — nothing about it has ever been on
   * screen — and opens the editor on a cold navigation, so the only place the
   * values on screen can come from is the detail fetch.
   *
   * Asserted against the API's own answer rather than against the string this
   * test passed in: the create and the read are two different routes, and a
   * comparison to a local constant cannot tell a page that renders the stored
   * row from one that renders nothing while the server holds something else.
   */
  test('a cold navigation to a pipeline populates the form from the server', async ({ page }) => {
    const name = `${AUTOTEST_PREFIX}cold-${String(Date.now()).slice(-7)}`;
    const seeded = await createPipelineThroughApi(page.request, name, {
      description: `${AUTOTEST_PREFIX}cold load description`,
    });
    const pipeline: CreatedPipeline = {
      projectId: seeded.projectId,
      pipelineId: seeded.id,
      versionId: seeded.versionId,
    };
    created.push(pipeline);

    // What the SERVER holds, read before the browser goes anywhere near it.
    const stored = await readStoredApplication(page, pipeline);
    expect(stored.name, 'the API create must have stored the name it was given').toBe(name);

    await openConfigurationForm(page, pipeline);

    await expect(page.getByTestId('agent-name-input')).toHaveValue(stored.name);
    await expect(page.getByTestId('agent-description-input')).toHaveValue(stored.description);

    // The editor opened on the PIPELINE surface, not the agent one. Both
    // routes render `CreateAgentForm`'s inputs, so the two fields above are
    // identical on either — the flow canvas is what makes this the pipeline
    // editor, and a pipeline that opened without one is a pipeline nobody can
    // edit.
    await expect(page.getByTestId('rf__wrapper')).toBeVisible({ timeout: 30_000 });
    await expect(page.locator('.react-flow__node[data-id="END"]')).toBeVisible({ timeout: 20_000 });
  });

  test('the Information panel shows the ids an external caller needs', async ({ page }) => {
    const pipeline = await createPipeline(page, `${AUTOTEST_PREFIX}cfg-info`);
    await openConfigurationForm(page, pipeline);

    const information = page.getByTestId('agent-information-section');
    await expect(information).toBeVisible({ timeout: 30_000 });
    await expect(information).toContainText(pipeline.pipelineId);
    await expect(information).toContainText(pipeline.versionId);
  });
});
