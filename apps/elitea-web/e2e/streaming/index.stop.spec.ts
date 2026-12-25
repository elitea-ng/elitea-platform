/**
 * Stop on a running index (issue 3428).
 *
 * The report: Stop asked for confirmation, the cancel request answered 204,
 * and the index stayed "In Progress" with a Stop button, after a reload too.
 * The server recorded only the job's desired state and left the index row
 * `in_progress` until the worker or the outbox settled the job. Stop now ends
 * the row itself: `cancelled`, or how the run had already ended when Stop
 * came too late.
 *
 * Runs in the `index-stream` project (`/streaming\/index\..+\.spec\.ts/`):
 * only that stack has the runtime plane and a worker, as
 * `index.lifecycle.spec.ts`'s header explains.
 *
 * The first list read after the 204 is the assertion that fails on the old
 * code: the worker cannot have settled the job between the cancel request and
 * that read, so the row it returned was always `in_progress`.
 */
import { expect, test, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { testGuid } from '../../scripts/lib/test-guids.mjs';

/** The toolkit `seed-index` provisions — see `index.streaming.spec.ts`. */
const TOOLKIT_ID = testGuid(9002);
const BUCKET = 'elitea-artifacts';
/** Enough documents that the run is still writing when Stop is pressed. */
const DOCUMENTS = 40;

const INDEX_META_RE = /\/elitea_core\/index_meta\/prompt_lib\/([0-9a-f-]{36})\/[0-9a-f-]{36}/;
const INDEX_CANCEL_RE = /\/elitea_core\/index_cancel\/prompt_lib\/[0-9a-f-]{36}\/[0-9a-f-]{36}\//;
const START_RE = /\/elitea_core\/test_toolkit_tool\/prompt_lib\/([0-9a-f-]{36})/;

type StoredIndex = { readonly id?: string; readonly metadata?: Record<string, unknown> };

/** The states a run ends in. `in_progress` (and `created`) are not among them. */
const FINAL_STATES = ['cancelled', 'completed', 'partly_indexed', 'failed'];

async function readStoredState(page: Page, projectId: string, name: string): Promise<string> {
  const stored = await page.request.get(`${BASE_URL}/api/v2/elitea_core/index_meta/prompt_lib/${projectId}/${TOOLKIT_ID}`);
  if (!stored.ok()) return '';
  const body = (await stored.json()) as unknown;
  const rows = Array.isArray(body) ? (body as StoredIndex[]) : [];
  return String(rows.find((row) => row.metadata?.['collection'] === name)?.metadata?.['state'] ?? '');
}

async function seedDocuments(page: Page, projectId: string): Promise<void> {
  const created = await page.request.post(`${BASE_URL}/api/v2/artifacts/buckets/${projectId}`, { data: { name: BUCKET }, timeout: 30_000 });
  expect([200, 201, 409], `creating the bucket answered ${created.status()}`).toContain(created.status());
  const stamp = String(Date.now());
  for (let n = 0; n < DOCUMENTS; n += 1) {
    const key = `e2e-stop-${stamp}-${String(n)}.txt`;
    const uploaded = await page.request.post(`${BASE_URL}/api/v2/artifacts/objects/${projectId}/${BUCKET}?overwrite=true`, {
      multipart: { file: { name: key, mimeType: 'text/plain', buffer: Buffer.from(`elitea stop document ${stamp} ${String(n)}`, 'utf8') } },
      timeout: 30_000,
    });
    expect(uploaded.ok(), `uploading ${key} answered ${uploaded.status()}`).toBe(true);
  }
}

test('Stop on a running index ends it on the server and on the card, with a Stop confirmation', async ({ page }) => {
  test.setTimeout(240_000);

  await page.goto(`${BASE_URL}/app/toolkits/all/${TOOLKIT_ID}`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByRole('tab', { name: 'Indexes' })).toBeVisible({ timeout: 30_000 });
  const listed = page.waitForResponse((r) => INDEX_META_RE.test(r.url()), { timeout: 30_000 });
  await page.getByRole('tab', { name: 'Indexes' }).click();
  const panel = page.getByTestId('edit-toolkit-indexes-tab-panel');
  await expect(panel).toBeVisible({ timeout: 15_000 });
  const projectId = INDEX_META_RE.exec((await listed).url())?.[1] ?? '';
  expect(projectId, 'the rail must list this toolkit inside a project').not.toBe('');

  await seedDocuments(page, projectId);

  await panel.getByRole('button', { name: 'Add index' }).click();
  const nameField = page.getByLabel('Index Name', { exact: true });
  await expect(nameField).toBeVisible({ timeout: 20_000 });
  const name = `e2s${String(Date.now() % 100_000_000)}`;
  await nameField.fill(name);
  const started = page.waitForResponse((r) => START_RE.test(r.url()) && r.request().method() === 'POST', { timeout: 40_000 });
  await page.getByRole('button', { name: 'Index', exact: true }).click();
  expect((await started).status(), 'the index run must be admitted').toBe(200);

  // Stop appears once the card knows the run's task id.
  const stopButton = panel.getByRole('button', { name: 'Stop' });
  await expect(stopButton, 'a running index offers Stop').toBeVisible({ timeout: 30_000 });
  await stopButton.click();

  // The confirmation names its action: one Cancel, one Stop, no "Discard".
  const dialog = page.getByRole('dialog');
  await expect(dialog).toBeVisible({ timeout: 10_000 });
  await expect(dialog.getByRole('button', { name: 'Cancel' })).toHaveCount(1);
  await expect(dialog.getByRole('button', { name: 'Discard' })).toHaveCount(0);

  const cancelled = page.waitForResponse((r) => INDEX_CANCEL_RE.test(r.url()) && r.request().method() === 'DELETE', { timeout: 30_000 });
  await dialog.getByRole('button', { name: 'Stop', exact: true }).click();
  expect((await cancelled).status(), 'the Stop request keeps its 204').toBe(204);

  // The server's own record, read straight after the 204.
  expect(FINAL_STATES, 'Stop must leave the index in a final state at once').toContain(await readStoredState(page, projectId, name));

  // The card follows without a reload, and still does after one.
  await expect(panel.getByRole('button', { name: 'Reindex' }), 'the stopped card offers Reindex').toBeVisible({ timeout: 15_000 });
  await expect(panel.getByRole('button', { name: 'Stop' })).toHaveCount(0);

  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('tab', { name: 'Indexes' }).click();
  await expect(panel.getByText(name).first()).toBeVisible({ timeout: 30_000 });
  expect(FINAL_STATES, 'the stopped index must stay final after a reload').toContain(await readStoredState(page, projectId, name));
});
