/**
 * Build with AI on a new pipeline (ADR-0037 amendment 1), end to end on the
 * mock model: describe, review, accept the item that adds reach, apply to the
 * editor, and find that nothing was saved.
 *
 * The mock model answers a draft whose prompt carries `[[mock:pipeline_draft]]`
 * with one fixed pipeline of a single llm node that reads one project secret
 * (`PIPELINE_DRAFT_REPLY` in `deploy/mock-llm/server.py`). The server turns it
 * into YAML, validates it and lists the secret in the reach list, which is why
 * the review has exactly one item to accept. The journey creates the secret
 * first; a code node would need the code sandbox, which this stack has not.
 * A Go test runs that same answer through the real Build route, so it cannot go
 * stale against the validator.
 *
 * It lives with the `chat.*` journeys because only their stack runs the mock
 * model; the sharded browser journeys have none.
 *
 * What this proves that the unit tests cannot: the four layers agree on one
 * wire (dialog, stream, validator, editor buffer), and a click that is applied
 * and not saved leaves no pipeline behind.
 */
import { expect, test, type APIRequestContext, type Request } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { API_BASE, clearMockLlmJournal, clickCreateButton, readCallerPersonalProjectId, readMockLlmJournal, type MockLlmJournalEntry } from '../fixtures/api';

const PROBE_NODE_ID = 'autotest_draft_probe';
const MARKER = '[[mock:pipeline_draft]]';
/** The secret the mock's fixed pipeline reads. */
const SECRET_NAME = 'autotest_draft_secret';

/** The project this persona works in, and so the project the draft is made in: its personal one. */
async function draftProject(request: APIRequestContext): Promise<string> {
  const projectId = await readCallerPersonalProjectId(request);
  expect(projectId, 'the chat persona has a personal project').not.toBe('');
  return projectId;
}

/** The mock sets `mode` from the marker in the prompt and from nothing else, so this is the journal filtered by the marker: other specs' calls on the same mock do not count. */
const isDraftCall = (entry: MockLlmJournalEntry): boolean => entry.mode === 'pipeline_draft';

/** A request that would store a pipeline or a version of one. The draft routes only read, so they are not among them. */
function isStoringRequest(request: Request): boolean {
  const { pathname } = new URL(request.url());
  return request.method() !== 'GET' && /\/elitea_core\/(applications?|versions?)\//.test(pathname) && !pathname.includes('_pipeline_draft');
}

test.beforeEach(async ({ request }) => {
  const url = `${API_BASE}/secrets/secrets/default/${await draftProject(request)}`;
  const created = await request.post(url, { data: { name: SECRET_NAME, value: 'autotest value' } });
  // 400: an earlier attempt that did not end left the secret behind.
  expect([201, 400], `POST ${url}: ${await created.text()}`).toContain(created.status());
});

test.afterEach(async ({ request }) => {
  const url = `${API_BASE}/secrets/secret/default/${await draftProject(request)}/${SECRET_NAME}`;
  const deleted = await request.delete(url);
  expect(deleted.ok(), `DELETE ${url} -> ${deleted.status()}`).toBe(true);
});

test('Build with AI drafts a pipeline, Apply to Editor waits for the acceptance, and nothing is saved', async ({ page }) => {
  await clearMockLlmJournal(page);
  await page.goto(BASE_URL + '/app/pipelines/my');
  await page.waitForURL('**/pipelines**', { timeout: 15_000 });
  await clickCreateButton(page);
  await page.waitForURL('**/app/pipelines/create**', { timeout: 15_000 });
  // From here on, a request that stores a pipeline or a version is a failure of this journey.
  const storing: string[] = [];
  page.on('request', (request) => {
    if (isStoringRequest(request)) storing.push(`${request.method()} ${new URL(request.url()).pathname}`);
  });

  await page.getByTestId('pipeline-build-with-ai-button').click();
  const dialog = page.getByTestId('pipeline-draft-dialog');
  await expect(dialog).toBeVisible();
  // The create page was loaded and the click waited for the page, so the editor's answer is settled: it either says that something is unsaved, or Generate is ready.
  await dialog.getByLabel('Your request').fill(`${MARKER} a pipeline that reads one secret`);
  const unsaved = dialog.getByLabel('Replace my unsaved changes if I apply the draft');
  const generate = dialog.getByTestId('draft-generate');
  await expect(unsaved.or(generate.and(page.locator(':enabled')))).toBeVisible();
  if ((await unsaved.count()) > 0) await unsaved.check();
  await expect(generate).toBeEnabled();
  await generate.click();

  // The review: the secret is listed by its name, not ticked, and Apply waits.
  const apply = dialog.getByTestId('draft-apply');
  await expect(apply).toBeVisible({ timeout: 30_000 });
  await expect(apply).toBeDisabled();
  await expect(dialog.getByTestId(`reach-item-secret:${PROBE_NODE_ID}:${SECRET_NAME}`)).toContainText(SECRET_NAME);
  const acknowledgement = dialog.getByRole('checkbox');
  await expect(acknowledgement).toHaveCount(1);
  await expect(acknowledgement).not.toBeChecked();
  await expect(dialog.getByTestId('structural-diff')).toContainText(PROBE_NODE_ID);

  await acknowledgement.check();
  await expect(apply).toBeEnabled();
  await apply.click();
  await expect(dialog).toBeHidden();

  // The draft is in the editor buffer, as an unsaved change on the create page.
  await page.getByRole('button', { name: 'YAML', exact: true }).click();
  await expect(page.getByTestId('pipeline-yaml-editor').locator('.cm-content')).toContainText(PROBE_NODE_ID);
  await expect(page).toHaveURL(/\/app\/pipelines\/create/);

  // At most two model calls for the click (the draft and one repair), and the mock served the draft mode.
  const drafts = (await readMockLlmJournal(page)).filter(isDraftCall);
  expect(drafts.length).toBeGreaterThanOrEqual(1);
  expect(drafts.length).toBeLessThanOrEqual(2);

  // Apply changed the editor and nothing else: no request stored a pipeline or a version.
  expect(storing, 'Apply to Editor must not store anything').toEqual([]);
});
