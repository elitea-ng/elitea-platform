/**
 * Journey 14b: publish an agent, see it under Published and in the Catalog,
 * unpublish it, fork it, import it back, and attach a skill to it.
 *
 * A SEPARATE file from `agents.lifecycle.spec.ts` on purpose. That file's J14
 * is the create-and-persist journey and its J15 the version journey; both are
 * owned elsewhere in this wave. Putting these here keeps the two edits apart.
 *
 * Every assertion below is unconditional. The predecessor of this coverage was
 * an `if (await publishButton.isVisible().catch(() => false))` block, which
 * passed for a year because no such control existed (#119, #120). The rule
 * that replaces it: assert the ROW, through the route the UI itself calls, and
 * never accept a control's presence as evidence that it does anything.
 */
import { test, expect } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import {
  API_BASE,
  AUTOTEST_PREFIX,
  createAgent,
  createAgentWithVersion,
  DEFAULT_PROJECT_ID,
  deleteAgent,
  PUBLISHABLE_TAGS,
  readAgentList,
  readApplicationVersions,
  readCatalogueModels,
  readVersion,
  resolveCatalogueProjectId,
} from '../../fixtures/api';
import {
  neverOnLiveTarget,
  rethrowSkipAfterCleanup,
  skipWhenApplicationSkillsAbsent,
} from '../../fixtures/deployment';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { createScratchProject, deleteScratchProject, type ScratchProject } from '../../fixtures/scratchProject';

import type { APIRequestContext, Page } from '@playwright/test';

/** A name unique per run, so two runs on one stack cannot collide on the version-name UNIQUE. */
function uniqueName(stem: string): string {
  return `${AUTOTEST_PREFIX}${stem}-${String(Date.now()).slice(-7)}`;
}

/**
 * Creates an agent that CAN pass publish validation.
 *
 * `createAgent` seeds "You are a helpful assistant." — 28 characters — and the
 * server's own validation raises a CRITICAL issue below 50
 * (`runPublishValidation`, internal/api/v2/eliteacore/handler.go). An agent
 * built by the shared fixture therefore cannot be published at all, so the
 * publishable one is created here with instructions long enough to pass and
 * the starters and tags the warnings ask for.
 */
async function createPublishableAgent(
  request: APIRequestContext,
  name: string,
  projectId: string = DEFAULT_PROJECT_ID,
): Promise<{ readonly id: string; readonly versionId: string }> {
  const response = await request.post(`${API_BASE}/elitea_core/applications/prompt_lib/${projectId}`, {
    data: {
      name,
      description: 'An agent created by the publishing journey, with enough content to pass validation.',
      type: 'agent',
      versions: [
        {
          name: 'base',
          agent_type: 'openai',
          instructions:
            'You are a meeting preparation assistant. Turn the notes, transcripts and agendas the user gives you into a short briefing that names the people involved, the decisions still open and the questions worth asking.',
          welcome_message: 'Send me your notes and I will prepare a briefing.',
          conversation_starters: ['Summarise these notes.', 'What should I ask in this meeting?'],
          // #913 — an untagged version is a Critical now, and the publish
          // route refuses a FAIL inline. See `PUBLISHABLE_TAGS`.
          tags: [...PUBLISHABLE_TAGS],
        },
      ],
    },
  });
  if (!response.ok()) {
    throw new Error(`createPublishableAgent: ${response.status()}: ${(await response.text()).slice(0, 300)}`);
  }
  const body = await response.json();
  return { id: String(body.id), versionId: String(body.version_details?.id) };
}

/** Opens the editor of an agent that already exists, on its `all` tab. */
async function openAgentEditor(page: Page, agentId: string): Promise<void> {
  await page.goto(`${BASE_URL}/app/agents/all/${agentId}`);
  await expect(page.getByTestId('edit-application-configuration-tab-panel')).toBeVisible({ timeout: 20_000 });
}


/**
 * Chooses a publish category.
 *
 * REQUIRED by the wizard: ELITEA Catalog buckets published agents by
 * `meta.category` and renders no bucket for one that has none, so a publish
 * without a category is published and invisible.
 */
async function chooseCategory(page: Page, name = 'Development'): Promise<void> {
  // The combobox ROLE, not the testid: MUI puts the testid on the Select root
  // and the click target is the inner element that carries the role. This is
  // the same interaction the unit tests drive.
  await openMuiSelect(page.getByTestId('publish-version-dialog').getByRole('combobox'));
  await page.getByRole('option', { name, exact: true }).click();
}

async function openLifecycleMenu(page: Page): Promise<void> {
  await page.getByTestId('agent-lifecycle-menu-button').click();
}

/**
 * The id of the agent of this name that is NOT the original — the row the
 * fork wrote.
 *
 * Found by name and then narrowed by id, because nothing makes
 * `applications.name` unique and the fork deliberately keeps the name it
 * copied.
 */
async function forkedCopyId(
  request: APIRequestContext,
  projectId: string,
  name: string,
  sourceId: string,
): Promise<string | undefined> {
  const list = await request.get(
    `${API_BASE}/elitea_core/applications/prompt_lib/${projectId}?agents_type=classic`,
  );
  expect(list.ok(), `the agent list answered ${list.status()}`).toBe(true);
  const body = await list.json();
  const rows: readonly { readonly id?: unknown; readonly name?: string }[] = body?.rows ?? body?.items ?? [];
  return rows
    .filter((row) => row.name === name && String(row.id) !== sourceId)
    .map((row) => String(row.id))[0];
}

/** Reads the catalogue through the route ELITEA Catalog itself calls. */
async function catalogNames(request: APIRequestContext): Promise<readonly string[]> {
  const response = await request.get(`${API_BASE}/elitea_core/public_applications/prompt_lib`);
  expect(response.ok(), `public_applications returned ${response.status()}`).toBe(true);
  const body = await response.json();
  const rows: readonly { readonly name?: string }[] = body?.rows ?? [];
  return rows.map((row) => row.name ?? '');
}

test.describe('J14b: the agent publish plane', () => {
  test('publish puts the agent under Published and into the Catalog; unpublish takes it out of both', async ({
    page,
    request,
  }) => {
    neverOnLiveTarget("publishes into the deployment's public catalogue");
    test.setTimeout(120_000);
    const name = uniqueName('publishable');
    const agent = await createPublishableAgent(request, name);
    const versionName = `rel${String(Date.now()).slice(-6)}`;

    try {
      await openAgentEditor(page, agent.id);

      await openLifecycleMenu(page);
      await page.getByTestId('agent-publish-menuitem').click();
      await expect(page.getByTestId('publish-version-dialog')).toBeVisible();

      await page.getByTestId('publish-version-name').fill(versionName);
      await chooseCategory(page);
      await page.getByTestId('publish-terms-agree').check();

      // Step 1 → 2. The wizard advances only when the validation ANSWER
      // arrives, so the status element is the proof the round trip happened.
      const validateResponse = page.waitForResponse(
        (response) => response.url().includes('/publish_validate/') && response.request().method() === 'POST',
      );
      await page.getByRole('button', { name: 'Continue' }).click();
      await validateResponse;
      await expect(page.getByTestId('publish-validation-status')).toBeVisible({ timeout: 20_000 });

      // Step 2 → 3, and the publish itself. The response is read directly
      // rather than inferred from a toast: the catalogue ids are what tell
      // the two halves of "published" apart.
      const publishResponse = page.waitForResponse(
        (response) =>
          /\/publish\/prompt_lib\//.test(response.url()) && response.request().method() === 'POST',
      );
      await page.getByRole('button', { name: 'Publish' }).click();
      const published = await publishResponse;
      expect(published.status(), await published.text()).toBe(200);
      const publishBody = await published.json();
      expect(publishBody.public_version_id, 'publish named no version').toBeTruthy();

      // (a) the agent's OWN project now holds a published version — this is
      // what the Published tab lists.
      const versionsResponse = await request.get(
        `${API_BASE}/elitea_core/application/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.id}`,
      );
      expect(versionsResponse.ok()).toBe(true);
      const detail = await versionsResponse.json();
      const versions: readonly { readonly name?: string; readonly status?: string }[] = detail?.versions ?? [];
      expect(
        versions.some((version) => version.name === versionName && version.status === 'published'),
        `no published version named ${versionName} in ${JSON.stringify(versions)}`,
      ).toBe(true);

      // (b) ELITEA Catalog serves it. Before the catalogue twin landed this
      // was the half that silently did not happen: the tab listed the agent
      // and the catalogue stayed empty, with no error on either side.
      await expect
        .poll(async () => (await catalogNames(request)).includes(name), { timeout: 20_000 })
        .toBe(true);

      // The category rides along on the catalogue row. Without it the hub
      // buckets the agent into a category it renders no chip for, so the
      // Catalog page shows "No agents found" over a row the API is serving.
      const catalogued = await request.get(`${API_BASE}/elitea_core/public_applications/prompt_lib`);
      const cataloguedBody = await catalogued.json();
      const row = (cataloguedBody.rows ?? []).find((candidate: { name?: string }) => candidate.name === name);
      expect(row?.meta?.category, 'the catalogue row carries no category').toBe('Development');

      // (c) the Published TAB shows it — the screen, not only the API.
      await page.goto(`${BASE_URL}/app/agents/published`);
      await expect(page.getByText(name).first()).toBeVisible({ timeout: 20_000 });

      // ── unpublish ────────────────────────────────────────────────────────
      await openAgentEditor(page, agent.id);
      // The version selector must be on the PUBLISHED version for the menu to
      // offer Unpublish; the editor opens on the default version, so the
      // published clone is selected through the URL.
      await page.goto(`${BASE_URL}/app/agents/all/${agent.id}/${String(publishBody.public_version_id)}`);
      await expect(page.getByTestId('edit-application-configuration-tab-panel')).toBeVisible({ timeout: 20_000 });

      await openLifecycleMenu(page);
      const unpublishResponse = page.waitForResponse(
        (response) => response.url().includes('/unpublish/') && response.request().method() === 'POST',
      );
      await page.getByTestId('agent-unpublish-menuitem').click();
      // Issue 3439: Unpublish confirms first, and the notice outlives the
      // refetch the mutation triggers.
      const confirm = page.getByTestId('agent-unpublish-confirm');
      await expect(confirm).toBeVisible();
      await confirm.getByRole('button', { name: 'Unpublish' }).click();
      const unpublished = await unpublishResponse;
      expect(unpublished.status(), await unpublished.text()).toBe(200);
      await expect(page.getByTestId('lifecycle-notice')).toHaveText('This version is no longer published.', {
        timeout: 20_000,
      });

      // Out of the catalogue again. An agent that stays there after its author
      // took it down is the one failure the publish terms promise cannot happen.
      await expect
        .poll(async () => (await catalogNames(request)).includes(name), { timeout: 20_000 })
        .toBe(false);
    } finally {
      await deleteAgent(request, agent.id);
    }
  });

  // The other half of the wizard, and the one a sparse agent actually meets.
  // `publish_validate` answers 422 on FAIL with the same body it uses for a
  // pass; rendered as a transport error, the author would be told "the request
  // failed" for the one case where it ran and said no.
  test('a sparse agent is refused by validation and never reaches publish', async ({ page, request }) => {
    // It presses the real Publish button: should validation regress, that
    // click would publish into the deployment's catalogue.
    neverOnLiveTarget('presses Publish, which a validation regression would let through to the catalogue');
    const name = uniqueName('sparse');
    // The shared fixture's instructions are 28 characters. The server raises a
    // CRITICAL issue below 50, so this agent cannot be published — which is
    // exactly the state under test.
    const agent = await createAgent(request, name);

    try {
      await openAgentEditor(page, agent.id);
      await openLifecycleMenu(page);
      await page.getByTestId('agent-publish-menuitem').click();

      await page.getByTestId('publish-version-name').fill(`rel${String(Date.now()).slice(-6)}`);
      await chooseCategory(page);
      await page.getByTestId('publish-terms-agree').check();

      const validateResponse = page.waitForResponse(
        (response) => response.url().includes('/publish_validate/') && response.request().method() === 'POST',
      );
      await page.getByRole('button', { name: 'Continue' }).click();
      const validated = await validateResponse;
      expect(validated.status(), 'a sparse agent must FAIL validation').toBe(422);

      await expect(page.getByTestId('publish-validation-status')).toHaveText('FAIL');
      await expect(page.getByTestId('publish-validation-report')).toContainText('instructions are too short');

      // The button is still there; clicking it must reach no publish route.
      let publishCalls = 0;
      page.on('request', (request_) => {
        if (/\/publish\/prompt_lib\//.test(request_.url())) publishCalls += 1;
      });
      await page.getByRole('button', { name: 'Publish' }).click();
      await page.waitForTimeout(1_000);
      expect(publishCalls, 'a FAILed validation must not publish').toBe(0);
    } finally {
      await deleteAgent(request, agent.id);
    }
  });

  test('fork copies the agent into the chosen project', async ({ page, request }) => {
    const name = uniqueName('forkable');
    const agent = await createAgent(request, name);
    let created: ScratchProject | undefined;
    let copyId: string | undefined;

    try {
      // The dialog starts with no project and never offers the source project, so the
      // copy goes into a project of its own that the signed-in personas may create in.
      const target = await createScratchProject('agents-fork');
      created = target;
      await openAgentEditor(page, agent.id);
      await openLifecycleMenu(page);

      // The fork document is READ with `?fork=true` when the dialog OPENS, and
      // WRITTEN when Fork is pressed. Each wait is registered before the click
      // that causes it.
      const exportResponse = page.waitForResponse(
        (response) => response.url().includes('/export_import/') && response.url().includes('fork=true'),
      );
      await page.getByTestId('agent-fork-menuitem').click();
      const dialog = page.getByTestId('fork-entity-dialog');
      await expect(dialog).toBeVisible();
      expect((await exportResponse).ok(), 'the fork document must be read when the dialog opens').toBe(true);

      // No project is chosen yet: Fork is off until one is picked.
      const forkButton = page.getByRole('button', { name: 'Fork', exact: true });
      await expect(forkButton).toBeDisabled();
      await openMuiSelect(dialog.getByRole('combobox'));
      await page.getByRole('option', { name: target.name }).click();

      const forkResponse = page.waitForResponse(
        (response) => /\/fork\/prompt_lib\//.test(response.url()) && response.request().method() === 'POST',
      );
      await forkButton.click();
      const forked = await forkResponse;
      expect([201, 207], await forked.text()).toContain(forked.status());

      // The dialog stays open as "Fork Complete".
      await expect(page.getByTestId('fork-complete-dialog')).toBeVisible();
      await expect(page.getByTestId('fork-complete-dialog').getByText('Fork Complete')).toBeVisible();

      // The copy exists in the TARGET project, as its own row.
      await expect
        .poll(
          async () => {
            const list = await request.get(
              `${API_BASE}/elitea_core/applications/prompt_lib/${target.id}?agents_type=classic`,
            );
            const body = await list.json();
            const rows: readonly { readonly name?: string }[] = body?.rows ?? body?.items ?? [];
            return rows.filter((row) => row.name === name).length;
          },
          { timeout: 20_000 },
        )
        .toBe(1);

      /*
       * …and the copy is a FORK, not just a second agent of the same name.
       *
       * Two rewrites separate the two, and both live only in the fork writer
       * (`eliteacore/handler.go`, `Fork`): the copy's model is re-pointed at
       * the project that now owns it, and the version records the agent and
       * the project it came from. The route was once served by the IMPORT
       * handler, which does neither, and the row-count assertion above passes
       * either way — so without these reads this journey could not tell a fork
       * from a plain copy. The cross-project half of the same contract is asserted
       * through the API in `e2e/journeys/api/api.import-wizard.spec.ts`.
       */
      copyId = await forkedCopyId(request, target.id, name, agent.id);
      expect(copyId, 'the fork wrote no second row for this name').toBeDefined();
      const copy = await request.get(
        `${API_BASE}/elitea_core/application/prompt_lib/${target.id}/${copyId ?? ''}`,
      );
      expect(copy.ok(), `the copy read answered ${copy.status()}`).toBe(true);
      const copyBody = await copy.json();
      const copiedVersion = copyBody?.version_details ?? copyBody?.versions?.[0] ?? {};
      expect(String(copiedVersion?.meta?.parent_entity_id ?? '')).toBe(agent.id);
      expect(String(copiedVersion?.meta?.parent_project_id ?? '')).toBe(DEFAULT_PROJECT_ID);
      expect(String(copiedVersion?.llm_settings?.model_project_id ?? '')).toBe(target.id);
    } finally {
      // The copy is deleted in the project it lives in, and so is its project.
      if (copyId !== undefined && created !== undefined) await deleteAgent(request, copyId, created.id);
      await deleteAgent(request, agent.id);
      await deleteScratchProject(created);
    }
  });

  test('import round-trips an exported agent back into the project', async ({ page, request }) => {
    const name = uniqueName('exportable');
    const agent = await createAgent(request, name);

    try {
      // The file the user would pick: this app's own export, read through the
      // same route the Export button uses.
      const exported = await request.get(
        `${API_BASE}/elitea_core/export_import/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.id}`,
      );
      expect(exported.ok(), `export returned ${exported.status()}`).toBe(true);
      const document = await exported.text();

      await page.goto(`${BASE_URL}/app/agents/all`);
      await expect(page.getByTestId('agents-import-button')).toBeVisible({ timeout: 20_000 });

      await page.setInputFiles('[data-testid="agents-import-input"]', {
        name: 'agent.json',
        mimeType: 'application/json',
        buffer: Buffer.from(document, 'utf8'),
      });

      // The preview names what is about to be created — the step that lets
      // someone notice they picked the wrong file.
      await expect(page.getByTestId('agents-import-dialog')).toBeVisible({ timeout: 10_000 });
      // A single agent's preview is its header (issue 3142): the name is the heading.
      await expect(page.getByTestId('agents-import-dialog').getByRole('heading', { name })).toBeVisible();

      const importResponse = page.waitForResponse(
        (response) => response.url().includes('/import_wizard/') && response.request().method() === 'POST',
      );
      await page.getByTestId('agents-import-confirm').click();
      const imported = await importResponse;
      expect([200, 201, 207], await imported.text()).toContain(imported.status());

      await expect
        .poll(
          async () => {
            const list = await request.get(
              `${API_BASE}/elitea_core/applications/prompt_lib/${DEFAULT_PROJECT_ID}?agents_type=classic`,
            );
            const body = await list.json();
            const rows: readonly { readonly name?: string }[] = body?.rows ?? body?.items ?? [];
            return rows.filter((row) => row.name === name).length;
          },
          { timeout: 20_000 },
        )
        .toBeGreaterThan(1);
    } finally {
      await deleteAgent(request, agent.id);
    }
  });

  test('a created skill can be attached to an agent and is listed on its editor', async ({ page, request }) => {
    const agentName = uniqueName('skilled');
    const skillName = uniqueName('skill');
    const agent = await createAgent(request, agentName);
    // A deployment with ELITEA_APPLICATION_SKILLS_ENABLED off has no SKILLS
    // section to attach into — skipped there (the agent removed first), never
    // on the rig.
    await skipWhenApplicationSkillsAbsent(request, agent.versionId).catch((skipped: unknown) =>
      rethrowSkipAfterCleanup(skipped, () => deleteAgent(request, agent.id)),
    );

    const created = await request.post(`${API_BASE}/elitea_core/skills/prompt_lib/${DEFAULT_PROJECT_ID}`, {
      data: {
        name: skillName,
        description: 'attached by the e2e journey',
        versions: [{ name: 'base', instructions: 'Always answer in one sentence.' }],
      },
    });
    expect(created.ok(), `create skill returned ${created.status()}: ${await created.text()}`).toBe(true);
    const skill = await created.json();

    try {
      await openAgentEditor(page, agent.id);

      const section = page.getByTestId('agent-skills-section');
      await expect(section).toBeVisible({ timeout: 20_000 });
      await expect(page.getByTestId('agent-skills-counter')).toContainText('0/5');

      await page.getByTestId('agent-add-skill-button').click();
      const attachResponse = page.waitForResponse(
        (response) => /\/skill\/prompt_lib\//.test(response.url()) && response.request().method() === 'PATCH',
      );
      await page.getByTestId(`agent-skill-option-${String(skill.id)}`).click();
      const attached = await attachResponse;
      expect([200, 201], await attached.text()).toContain(attached.status());

      // The counter and the row, not just a 201: the read route is a different
      // route from the write, and #367 is the record of it answering with the
      // wrong rows at 200.
      await expect(page.getByTestId('agent-skills-counter')).toContainText('1/5', { timeout: 20_000 });
      await expect(page.getByTestId('agent-attached-skill')).toContainText(skillName);

      // It survives a reload, which is what proves the row was written and not
      // merely held in client state.
      await page.reload();
      await expect(page.getByTestId('agent-attached-skill')).toContainText(skillName, { timeout: 20_000 });

      // And the server's own read agrees.
      const readBack = await request.get(
        `${API_BASE}/elitea_core/application_skills/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.versionId}`,
      );
      expect(readBack.ok()).toBe(true);
      const listed = await readBack.json();
      const items: readonly { readonly name?: string }[] = listed?.items ?? [];
      expect(items.map((item) => item.name)).toContain(skillName);
    } finally {
      await request.delete(`${API_BASE}/elitea_core/skill/prompt_lib/${DEFAULT_PROJECT_ID}/${String(skill.id)}`);
      await deleteAgent(request, agent.id);
    }
  });
});

/**
 * The three publish rules that need no browser, ported from the legacy API
 * suite (cases PUB-03, PUB-09 and PUB-79).
 *
 * HERE, and not in `e2e/journeys/api/api.publish-lifecycle.spec.ts`, because
 * all three are about the project every persona already stands in — the one
 * this file's journeys publish from. The lifecycle file owns the cases that
 * need a SECOND project, where the author's schema and the catalogue's are not
 * the same schema.
 *
 * `request`, not `page`: each one is a statement about what the server allows,
 * and driving the wizard three more times would assert the dialog instead.
 */
test.describe('the publish rules the wizard rests on', () => {
  // Every case here publishes for real, which on a deployed instance writes a
  // twin into the public catalogue its users browse.
  test.beforeEach(() => {
    neverOnLiveTarget("publishes into the deployment's public catalogue");
  });

  /** Withdraw whatever is live, then delete — a live version refuses the delete. */
  async function withdrawAndDelete(request: APIRequestContext, agentId: string): Promise<void> {
    const detail = await request.get(
      `${API_BASE}/elitea_core/application/prompt_lib/${DEFAULT_PROJECT_ID}/${agentId}`,
    );
    if (detail.ok()) {
      const body = await detail.json();
      const versions: readonly { readonly id?: string; readonly status?: string }[] = body?.versions ?? [];
      for (const version of versions) {
        if (version.status === 'published') {
          await request.post(
            `${API_BASE}/elitea_core/unpublish/prompt_lib/${DEFAULT_PROJECT_ID}/${String(version.id)}`,
            { data: {} },
          );
        }
      }
    }
    await deleteAgent(request, agentId);
  }

  test('after a withdrawal the same version name is free again', async ({
    request,
  }) => {
    const name = uniqueName('republish');
    const agent = await createPublishableAgent(request, name);
    const first = `rel${String(Date.now()).slice(-6)}`;

    try {
      const published = await request.post(
        `${API_BASE}/elitea_core/publish/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.versionId}`,
        { data: { version_name: first } },
      );
      expect(published.status(), await published.text()).toBe(200);
      const cloneId = String((await published.json()).public_version_id);

      const withdrawn = await request.post(
        `${API_BASE}/elitea_core/unpublish/prompt_lib/${DEFAULT_PROJECT_ID}/${cloneId}`,
        { data: {} },
      );
      expect(withdrawn.status(), await withdrawn.text()).toBe(200);

      // "Unpublish, fix, publish again under the same name" is what an author
      // expects, and it used to be refused forever: the withdrawal REVERTED the
      // clone rather than deleting it and the reverted draft kept the release
      // name, which is unique per agent, so the name was spent for good. The
      // withdrawal now renames the clone it reverts, so the name comes back.
      const again = await request.post(
        `${API_BASE}/elitea_core/publish/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.versionId}`,
        { data: { version_name: first } },
      );
      expect(again.status(), await again.text()).toBe(200);

      // The withdrawn clone is still there — an author who withdrew a release
      // keeps the version they published — under a name that says what it is,
      // and the release name is held by the live version alone.
      const detail = await request.get(
        `${API_BASE}/elitea_core/application/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.id}`,
      );
      expect(detail.status(), await detail.text()).toBe(200);
      const versions: readonly { readonly id?: string; readonly name?: string; readonly status?: string }[] =
        (await detail.json())?.versions ?? [];
      const withdrawnClone = versions.find((version) => String(version.id) === cloneId);
      expect(withdrawnClone?.status).toBe('draft');
      expect(withdrawnClone?.name).toContain('-withdrawn-');
      const holders = versions.filter((version) => version.name === first);
      expect(holders).toHaveLength(1);
      expect(holders[0]?.status).toBe('published');

      // A different name goes through as well, which is what makes the answers
      // above rules about the NAME and not about the withdrawn agent.
      const second = await request.post(
        `${API_BASE}/elitea_core/publish/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.versionId}`,
        { data: { version_name: `${first}b` } },
      );
      expect(second.status(), await second.text()).toBe(200);
      await expect.poll(async () => (await catalogNames(request)).includes(name), { timeout: 20_000 }).toBe(true);
    } finally {
      await withdrawAndDelete(request, agent.id);
    }
  });

  test('two different agents may each publish a version of the same name', async ({ request }) => {
    const shared = `rel${String(Date.now()).slice(-6)}`;
    const firstName = uniqueName('samename-a');
    const secondName = uniqueName('samename-b');
    const first = await createPublishableAgent(request, firstName);
    const second = await createPublishableAgent(request, secondName);

    try {
      // The version-name uniqueness is per AGENT, not per project. A guard that
      // read it as per project would refuse the second publish here, and every
      // author on the deployment would be competing for names like `v1`.
      for (const agent of [first, second]) {
        const published = await request.post(
          `${API_BASE}/elitea_core/publish/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.versionId}`,
          { data: { version_name: shared } },
        );
        expect(published.status(), await published.text()).toBe(200);
      }

      await expect
        .poll(
          async () => {
            const names = await catalogNames(request);
            return names.includes(firstName) && names.includes(secondName);
          },
          { timeout: 20_000 },
        )
        .toBe(true);
    } finally {
      await withdrawAndDelete(request, first.id);
      await withdrawAndDelete(request, second.id);
    }
  });

  test('an agent bound to a shared model from the catalogue project publishes', async ({ request }) => {
    // The guard compares the version's `model_project_id` against the ONE
    // public project (`internal/publicproject`), so this case needs the id the
    // deployment actually resolved and a model that really lives there —
    // asserting on a literal would pass on a rig where the two disagree, which
    // is the state the guard exists to refuse.
    const catalogueProjectId = await resolveCatalogueProjectId(request);
    const models = await readCatalogueModels(request, catalogueProjectId);
    expect(models.length, 'the catalogue project serves no model').toBeGreaterThan(0);
    const model = models[0];
    if (!model) throw new Error('the catalogue project serves no model');

    const name = uniqueName('sharedmodel');
    const agent = await createAgentWithVersion(request, name, {
      instructions:
        'You are a meeting preparation assistant. Turn the notes and agendas the user gives you ' +
        'into a short briefing that names the open decisions and the questions worth asking.',
      welcomeMessage: 'Send me your notes.',
      conversationStarters: ['Summarise these notes.'],
      model: { modelName: model.name, modelProjectId: catalogueProjectId },
      // #913 — an untagged version is a Critical now, and the publish route
      // refuses a FAIL inline. See `PUBLISHABLE_TAGS`.
      tags: PUBLISHABLE_TAGS,
    });

    try {
      const published = await request.post(
        `${API_BASE}/elitea_core/publish/prompt_lib/${DEFAULT_PROJECT_ID}/${agent.versionId}`,
        { data: { version_name: `rel${String(Date.now()).slice(-6)}` } },
      );
      expect(published.status(), await published.text()).toBe(200);
      await expect.poll(async () => (await catalogNames(request)).includes(name), { timeout: 20_000 }).toBe(true);
    } finally {
      await withdrawAndDelete(request, agent.id);
    }
  });
});

/**
 * Publishing from INSIDE the catalogue project, ported from the legacy API
 * suite (cases PUB-31, PUB-36, PUB-38 and PUB-41).
 *
 * HERE, and not in `e2e/journeys/api/api.publish-immutability.spec.ts`,
 * because all four are about authoring IN the catalogue project (the public
 * project the server names; 99 on this rig, where the personas hold the same
 * roles as in project 1). That is what makes them a distinct set:
 * a publish issued from the catalogue project writes NO twin (the clone it
 * makes is already in the schema the catalogue reads), so the question these
 * cases ask is whether the agent is then listed ONCE or twice. The immutability
 * file owns the cases that need the author and the catalogue to be two
 * different schemas.
 *
 * `request`, not `page`: each one is a statement about what the server lists,
 * and driving the wizard again would assert the dialog instead.
 */
test.describe('publishing inside the catalogue project', () => {
  // Every case authors, publishes, lists and cleans up in the catalogue project
  // itself, so the author project and the catalogue are the SAME schema by
  // construction, whatever id the deployment gave it.
  let catalogueProjectId = '';

  test.beforeEach(async ({ request }) => {
    // Never on a live run, triage included: an in-place publish there would
    // land in the deployment's real catalogue.
    neverOnLiveTarget("publishes into the deployment's public catalogue");
    catalogueProjectId = await resolveCatalogueProjectId(request);
  });

  /** Withdraw whatever is live, then delete — a live version refuses the delete. */
  async function withdrawAndDeleteInPlace(
    request: APIRequestContext,
    agentId: string,
  ): Promise<void> {
    const versions = await readApplicationVersions(request, agentId, catalogueProjectId);
    for (const version of versions) {
      if (version.status === 'published') {
        await request.post(
          `${API_BASE}/elitea_core/unpublish/prompt_lib/${catalogueProjectId}/${version.id}`,
          { data: {} },
        );
      }
    }
    await deleteAgent(request, agentId, catalogueProjectId);
  }

  /** The rows the owner's own Agents listing holds under this name. */
  async function ownerListing(request: APIRequestContext, name: string) {
    const { rows } = await readAgentList(request, { query: name, projectId: catalogueProjectId });
    return rows.filter((row) => row.name === name);
  }

  test('an in-place publish lists the agent once in the catalogue and once in the owner listing', async ({
    request,
  }) => {
    // The premise, asserted: the agent is authored in the catalogue project, so
    // the publish below must write NO twin and answer with the SAME agent id.
    const name = uniqueName('inplace');
    const agent = await createPublishableAgent(request, name, catalogueProjectId);

    try {
      const before = await ownerListing(request, name);
      expect(before).toHaveLength(1);

      const published = await request.post(
        `${API_BASE}/elitea_core/publish/prompt_lib/${catalogueProjectId}/${agent.versionId}`,
        { data: { version_name: `rel${String(Date.now()).slice(-6)}` } },
      );
      expect(published.status(), await published.text()).toBe(200);
      const body = await published.json();
      // The SAME agent gains a version. A publish that created a second agent
      // record to hold the public copy would answer 200 with a different id
      // here, and the author would find their agent twice on their own screen.
      expect(String(body.public_agent_id)).toBe(agent.id);

      await expect
        .poll(async () => (await catalogNames(request)).filter((row) => row === name).length, {
          timeout: 20_000,
        })
        .toBe(1);

      const after = await ownerListing(request, name);
      expect(after).toHaveLength(1);
      expect(after[0]?.id).toBe(agent.id);
    } finally {
      await withdrawAndDeleteInPlace(request, agent.id);
    }
  });

  test('the draft stays editable after an in-place publish', async ({ request }) => {
    const name = uniqueName('inplacedraft');
    const agent = await createPublishableAgent(request, name, catalogueProjectId);
    const edited =
      'You are a meeting preparation assistant, and this sentence was written after the publish.';

    try {
      const published = await request.post(
        `${API_BASE}/elitea_core/publish/prompt_lib/${catalogueProjectId}/${agent.versionId}`,
        { data: { version_name: `rel${String(Date.now()).slice(-6)}` } },
      );
      expect(published.status(), await published.text()).toBe(200);

      // The freeze is on the published COPY. An author who publishes a release
      // and then cannot touch their own draft has lost the agent, and the
      // wizard offers no way back — so this is the half that makes publishing
      // usable rather than final.
      const saved = await request.put(
        `${API_BASE}/elitea_core/version/prompt_lib/${catalogueProjectId}/${agent.id}/${agent.versionId}`,
        { data: { instructions: edited } },
      );
      expect([200, 201], await saved.text()).toContain(saved.status());

      const stored = await readVersion(request, agent.id, agent.versionId, catalogueProjectId);
      expect(stored.instructions).toBe(edited);
      expect(stored.status, 'the publish moved the source version').toBe('draft');
    } finally {
      await withdrawAndDeleteInPlace(request, agent.id);
    }
  });

  test('a withdrawal leaves the agent in the owner listing and takes it out of the catalogue', async ({
    request,
  }) => {
    const name = uniqueName('inplacewithdraw');
    const agent = await createPublishableAgent(request, name, catalogueProjectId);

    try {
      const published = await request.post(
        `${API_BASE}/elitea_core/publish/prompt_lib/${catalogueProjectId}/${agent.versionId}`,
        { data: { version_name: `rel${String(Date.now()).slice(-6)}` } },
      );
      expect(published.status(), await published.text()).toBe(200);
      const cloneId = String((await published.json()).public_version_id);
      await expect
        .poll(async () => (await catalogNames(request)).includes(name), { timeout: 20_000 })
        .toBe(true);

      const withdrawn = await request.post(
        `${API_BASE}/elitea_core/unpublish/prompt_lib/${catalogueProjectId}/${cloneId}`,
        { data: {} },
      );
      expect(withdrawn.status(), await withdrawn.text()).toBe(200);

      // Out of the catalogue…
      await expect
        .poll(async () => (await catalogNames(request)).includes(name), { timeout: 20_000 })
        .toBe(false);
      // …and still the author's. A withdrawal that removed the agent from the
      // owner's own listing would read as a delete, and the author would have
      // no way to publish it again.
      expect(await ownerListing(request, name)).toHaveLength(1);
    } finally {
      await withdrawAndDeleteInPlace(request, agent.id);
    }
  });
});
