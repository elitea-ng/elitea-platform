/**
 * Onetest wave-1 tail (T1b, folder `export-import/fork`) — the Fork wizard's
 * own UI (`ForkEntityDialog.tsx`) and the "Forked from" indicator
 * (`ApplicationInformation.tsx`'s `ForkedFromRow`), neither of which
 * `agents.publishing.spec.ts`'s "fork copies the agent into the chosen
 * project" test covers: that test drives the happy path, while these look at
 * the dialog's own parts (title, MAIN ENTITY summary, the project list) and at
 * what the COPY shows about the original.
 *
 * The dialog starts with NO project and never offers the project the entity is
 * in, so every journey that forks needs a second project that the signed-in
 * persona may create in: `createScratchProject`. The dialog reads the fork
 * document when it OPENS, so the wait for that read is registered before the
 * click that opens it. The copy lives in the TARGET project: it is read,
 * opened and deleted there.
 *
 * ELITEA-0676 (dialog title, MAIN ENTITY summary, source project not in the
 * target list) is real: `ForkEntityDialog.tsx` filters the source project out
 * of the list it is given.
 *
 * ELITEA-0670 ("Forked from" link on the card/table list view) is FIXED
 * (#915): the List endpoint's own `is_forked` used to read
 * `applications.shared_id`, an unrelated catalog/publish column `Fork` never
 * writes, so a forked row's list entry always answered `is_forked: false`
 * (`repos/applications.go`'s `List`). The real signal — the first version's
 * `meta.parent_entity_id`/`parent_project_id`, the same pair
 * `ApplicationInformation.tsx`'s own "Forked from" row already reads off the
 * version detail — is what `List` reads now, merged onto the already-
 * permissive per-row `meta` so `shared/ui/EntityCardList`'s
 * `EntityListItem.forkedFrom` slot (`EntityCard.tsx`/`EntityListTable.tsx`)
 * has an id to link to. The original is in ANOTHER project than the copy, so
 * the table link selects the original's project first
 * (`useForkSourceLinks`). `ApplicationInformation.tsx`'s own in-editor row
 * stays plain non-navigable text: it reads the original by its project id and
 * shows its name.
 */
import { test, expect } from '@playwright/test';
import type { Locator, Page } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import {
  API_BASE,
  AUTOTEST_PREFIX,
  DEFAULT_PROJECT_ID,
  createAgent,
  deleteAgent,
  readApplicationVersions,
  readVersion,
} from '../../fixtures/api';
import { ensureProjectSelected } from '../../fixtures/project';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { createScratchProject, deleteScratchProject, type ScratchProject } from '../../fixtures/scratchProject';

function uniqueName(stem: string): string {
  return `${AUTOTEST_PREFIX}${stem}-${String(Date.now()).slice(-7)}`;
}

async function openAgentEditor(page: Page, agentId: string): Promise<void> {
  await page.goto(`${BASE_URL}/app/agents/all/${agentId}`);
  await expect(page.getByTestId('edit-application-configuration-tab-panel')).toBeVisible({ timeout: 20_000 });
}

async function openLifecycleMenu(page: Page): Promise<void> {
  await page.getByTestId('agent-lifecycle-menu-button').click();
}

/**
 * Opens the Fork dialog and waits for the fork document it reads on opening.
 * The wait is registered before the click that causes the read.
 */
async function openForkDialog(page: Page): Promise<Locator> {
  await openLifecycleMenu(page);
  const documentRead = page.waitForResponse(
    (response) =>
      response.request().method() === 'GET' &&
      response.url().includes('/export_import/') &&
      response.url().includes('fork=true'),
  );
  await page.getByTestId('agent-fork-menuitem').click();
  const dialog = page.getByTestId('fork-entity-dialog');
  await expect(dialog).toBeVisible();
  expect((await documentRead).ok(), 'the fork document must be read when the dialog opens').toBe(true);
  return dialog;
}

/** Chooses the target project in the dialog's select, then presses Fork and returns the fork's answer status. */
async function forkInto(page: Page, dialog: Locator, project: ScratchProject): Promise<number> {
  await openMuiSelect(dialog.getByRole('combobox'));
  await page.getByRole('option', { name: project.name }).click();
  const forkResponse = page.waitForResponse(
    (response) => /\/fork\/prompt_lib\//.test(response.url()) && response.request().method() === 'POST',
  );
  await page.getByRole('button', { name: 'Fork', exact: true }).click();
  return (await forkResponse).status();
}

async function forkedCopyId(
  request: Parameters<typeof createAgent>[0],
  projectId: string,
  name: string,
  sourceId: string,
): Promise<string | undefined> {
  const list = await request.get(`${API_BASE}/elitea_core/applications/prompt_lib/${projectId}?agents_type=classic`);
  expect(list.ok(), `the agent list answered ${list.status()}`).toBe(true);
  const body = await list.json();
  const rows: readonly { readonly id?: unknown; readonly name?: string }[] = body?.rows ?? body?.items ?? [];
  return rows.filter((row) => row.name === name && String(row.id) !== sourceId).map((row) => String(row.id))[0];
}

/* onetest: ELITEA-0676 — the Fork dialog opens titled "Fork parameters", shows the MAIN ENTITY name and type, starts with no project chosen, and the Fork action is named "Fork" and is off until a project is chosen. */
test('the fork dialog is titled "Fork parameters" and names the entity being forked', async ({ page, request }) => {
  const name = uniqueName('forkdialog');
  const agent = await createAgent(request, name);
  try {
    await openAgentEditor(page, agent.id);
    const dialog = await openForkDialog(page);

    await expect(dialog.getByText('Fork parameters')).toBeVisible();
    await expect(dialog.getByTestId('fork-entity-name')).toHaveText(name);
    await expect(dialog.getByText('Type: agent')).toBeVisible();
    await expect(dialog.getByRole('combobox')).toHaveText('Select project');
    await expect(page.getByRole('button', { name: 'Fork', exact: true })).toBeDisabled();
  } finally {
    await deleteAgent(request, agent.id);
  }
});

/* onetest: ELITEA-0676 — the fork target-project dropdown excludes the source project: `ForkEntityDialog`
   (src/features/agent-lifecycle/ui/ForkEntityDialog.tsx) filters the project the entity lives in out of the list. */
test('the fork target-project dropdown excludes the source project', async ({ page, request }) => {
  const name = uniqueName('forkdropdown');
  const agent = await createAgent(request, name);
  let target: ScratchProject | undefined;
  try {
    // A second project that the persona may create in, so the list is not empty.
    target = await createScratchProject('fork-dropdown');
    await openAgentEditor(page, agent.id);
    const dialog = await openForkDialog(page);

    await openMuiSelect(dialog.getByRole('combobox'));
    const options = page.getByRole('option');
    await expect(options.filter({ hasText: target.name })).toBeVisible({ timeout: 20_000 });

    // The SAME route the dropdown itself reads (`GET /projects/project/
    // default/{publicProjectId}`) — read directly, so "must be absent" is
    // checked against the current project's REAL name, not a UI guess.
    const projectList = await request.get(`${API_BASE}/projects/project/default`);
    expect(projectList.ok()).toBe(true);
    const rows = (await projectList.json()) as readonly { readonly id?: unknown; readonly name?: unknown }[];
    const currentProjectName = rows.find((row) => String(row.id) === DEFAULT_PROJECT_ID)?.name;
    expect(currentProjectName, 'could not resolve the current project name from the projects list').toBeDefined();
    await expect(options.filter({ hasText: String(currentProjectName) })).toHaveCount(0);
  } finally {
    await deleteAgent(request, agent.id);
    await deleteScratchProject(target);
  }
});

/* onetest: ELITEA-0670 (info-panel half, real) — the forked copy's own Information panel names the original agent under "Forked from:". */
test('the forked copy names its original under "Forked from:" on its own Information panel', async ({ page, request }) => {
  test.setTimeout(90_000);
  const name = uniqueName('forkedinfo');
  const agent = await createAgent(request, name);
  let target: ScratchProject | undefined;
  let copyId: string | undefined;
  try {
    target = await createScratchProject('fork-info');
    await openAgentEditor(page, agent.id);
    const dialog = await openForkDialog(page);
    expect([201, 207]).toContain(await forkInto(page, dialog, target));

    // The dialog stays open as "Fork Complete"; "Got it" opens the copy in the target project.
    const complete = page.getByTestId('fork-complete-dialog');
    await expect(complete.getByText('Fork Complete')).toBeVisible();

    copyId = await forkedCopyId(request, target.id, name, agent.id);
    expect(copyId, 'the fork wrote no second row in the target project').toBeDefined();

    await page.getByTestId('fork-complete-got-it').click();
    await expect(page).toHaveURL(new RegExp(`/agents/all/${copyId ?? ''}`), { timeout: 30_000 });
    await expect(page.getByTestId('edit-application-configuration-tab-panel')).toBeVisible({ timeout: 20_000 });

    await page.getByTestId('agent-information-section').click();
    await expect(page.getByText('Forked from:')).toBeVisible({ timeout: 10_000 });
    // The original lives in ANOTHER project: the row reads it there and shows its name.
    await expect(page.getByText(name, { exact: true }).last()).toBeVisible();
  } finally {
    if (copyId !== undefined && target !== undefined) await deleteAgent(request, copyId, target.id);
    await deleteAgent(request, agent.id);
    await deleteScratchProject(target);
  }
});

/* onetest: ELITEA-0670 (#915, FIXED) — "Forked from" now renders as a working navigation link on the Agents dashboard's card view, on top of the entity's own Information panel row. */
test('"Forked from" is a working link, visible on the Agents dashboard card and table rows', async ({ page, request }) => {
  test.setTimeout(90_000);
  const name = uniqueName('forkedcard');
  const agent = await createAgent(request, name);
  let target: ScratchProject | undefined;
  let copyId: string | undefined;
  try {
    target = await createScratchProject('fork-card');
    await openAgentEditor(page, agent.id);
    const dialog = await openForkDialog(page);
    expect([201, 207]).toContain(await forkInto(page, dialog, target));
    await expect(page.getByTestId('fork-complete-dialog')).toBeVisible();

    copyId = await forkedCopyId(request, target.id, name, agent.id);
    expect(copyId, 'the fork wrote no second row in the target project').toBeDefined();

    // The copy is in the target project, so the list is read in that project: "Got it" opens the copy
    // there and selects the project, then the list follows.
    await page.getByTestId('fork-complete-got-it').click();
    await expect(page).toHaveURL(new RegExp(`/agents/all/${copyId ?? ''}`), { timeout: 30_000 });
    await ensureProjectSelected(page, target.name);
    await page.goto(`${BASE_URL}/app/agents/my`);
    await page.getByPlaceholder(/search/i).fill(name);

    // CARD view: a marker, deliberately NOT a control. A focusable widget
    // nested in the compact tile's `role="button"` root is axe's
    // `nested-interactive` (impact "serious") — which is exactly what
    // `agents.lifecycle.spec.ts`'s a11y check caught when this shipped as a
    // `role="link"`. See `EntityCard.tsx`'s own comment. The card is found by
    // its own test id, never by walking up from the name: the rich Agents card
    // (#3133) nests the name deeper than the footer that holds the marker.
    const card = page.getByTestId('entity-card').filter({ hasText: name });
    const cardMarker = card.getByTestId('entity-card-forked-from');
    await expect(cardMarker, 'the card view must show the "Forked from" marker').toBeVisible({ timeout: 10_000 });
    await expect(card.getByRole('link', { name: /forked from/i }), 'and it must NOT be a nested control').toHaveCount(0);

    // TABLE view: a real link to the original — a `<tr>` carries no widget
    // role, so a link inside it nests nothing. The original is in another
    // project: the link selects that project, then opens the agent there.
    await page.getByTestId('agent-table-view-button').click();
    const forkedLink = page.getByTestId('entity-row-forked-from').first();
    await expect(forkedLink, 'the table view must show a "Forked from" link').toBeVisible({ timeout: 20_000 });
    await forkedLink.click();
    await expect(page).toHaveURL(new RegExp(`/agents/all/${agent.id}`));
  } finally {
    if (copyId !== undefined && target !== undefined) await deleteAgent(request, copyId, target.id);
    await deleteAgent(request, agent.id);
    await deleteScratchProject(target);
  }
});

/* #4955 / ADR-0080 — the agent editor's GENERAL section has an Auto-discovery switch under the description. It writes through its own route, keeps its value after a reload, and a fork keeps it off. */
test('the Auto-discovery switch is kept after a reload, and a fork keeps it off', async ({ page, request }) => {
  test.setTimeout(120_000);
  const name = uniqueName('discoveryoff');
  const agent = await createAgent(request, name);
  let target: ScratchProject | undefined;
  let copyId: string | undefined;
  try {
    await openAgentEditor(page, agent.id);
    const toggle = page.getByTestId('item-discovery-switch');
    await expect(toggle, 'a new agent is found by Auto-discovery').toBeChecked();

    const written = page.waitForResponse(
      (response) => response.url().includes('/version_discovery/prompt_lib/') && response.request().method() === 'PUT',
    );
    await toggle.click();
    expect((await written).ok(), 'the switch writes through its own route').toBe(true);
    expect((await readVersion(request, agent.id, agent.versionId)).meta['discovery_off']).toBe(true);

    // Before the page loads: the fork dialog offers the projects that the page read then.
    target = await createScratchProject('fork-discovery');
    await openAgentEditor(page, agent.id);
    await expect(page.getByTestId('item-discovery-switch'), 'the switch is read back from the server').not.toBeChecked();

    const dialog = await openForkDialog(page);
    expect([201, 207]).toContain(await forkInto(page, dialog, target));
    copyId = await forkedCopyId(request, target.id, name, agent.id);
    expect(copyId, 'the fork wrote no second row in the target project').toBeDefined();
    const copyVersions = await readApplicationVersions(request, copyId ?? '', target.id);
    const copy = await readVersion(request, copyId ?? '', copyVersions[0]?.id ?? '', target.id);
    expect(copy.meta['discovery_off'], 'a fork keeps the switch off').toBe(true);
  } finally {
    if (copyId !== undefined && target !== undefined) await deleteAgent(request, copyId, target.id);
    await deleteAgent(request, agent.id);
    await deleteScratchProject(target);
  }
});
