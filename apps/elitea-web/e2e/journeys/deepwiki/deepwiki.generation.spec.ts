/**
 * DWIKI-005 / 006 / 010 / 011 / 025 / 026 / 027 — the journeys that MUTATE toolkit 9002.
 *
 * DWIKI-026 (the code peek, issue 3994 L1) and DWIKI-027 (one page
 * regenerated, issue 3994 L7) run on the `deepwiki-stack` project only: they
 * need the engine sidecar's fixture, whose wiki names a commit and cites
 * code; the E2E stack's host fixture names neither.
 *
 * Serial on purpose: generation produces the wiki that delete removes, and
 * settings are saved before the run so the run carries them. Everything on
 * the platform side is real — the facade's vault credential resolution, the
 * mTLS hop, the callback bearer, the upload into the bucket; the provider
 * runs its fixture engine (ELITEA_DEEPWIKI_RUNNER=fixture), which is the
 * real runner with canned tool results.
 *
 * DWIKI-005 and 006 act on a run IN FLIGHT (stop it, reload over it), so the
 * fixture's run must outlast those interactions. scripts/deepwiki-e2e.sh
 * paces it at 3s a step (~15s a run): at 1s the whole run fit inside one slow
 * invoke + poll round trip on CI, the first poll drained every step AND the
 * terminal status, the panel went idle → completed without ever showing
 * running, and that run's wiki LANDED.
 *
 * A RETRY RESTARTS THE FILE, so it must not inherit an earlier attempt's
 * wiki or run: with the landed wiki above, every retried DWIKI-005 met the
 * "regenerate?" confirm and failed by construction, hiding the real failure.
 * beforeAll removes 9002's wiki; afterEach stops a run a failed test left going.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import {
  SEEDED,
  clearWiki,
  generateButton,
  listKeys,
  openDeepWiki,
  pickHeaderMenu,
  readObject,
  openAdvancedJson,
  replaceEditorText,
  stopGeneration,
  treePage,
} from './helpers';
import { testGuid } from '../../../scripts/lib/test-guids.mjs';

const TOOLKIT_PATH = `/app/deepwiki/${SEEDED.mutable.toolkitId}`;
const GENERATION_TIMEOUT = 90_000;
const INVOKE_PATH = `/api/v2/deepwiki/tools/${SEEDED.projectId}/wikis/generate_wiki/invoke`;

test.describe.configure({ mode: 'serial' });

test.describe('DeepWiki generation', () => {
  // A provider round trip through the facade, plus the fixture's paced steps:
  // longer than Playwright's 30s default, which killed a passing answer mid-poll.
  test.setTimeout(120_000);

  test.use({ storageState: STORAGE_STATE.member });

  test.beforeAll(async ({ browser }) => {
    const context = await browser.newContext({ storageState: STORAGE_STATE.member });
    try {
      await clearWiki(context.request, SEEDED.mutable.wikiId);
    } finally {
      await context.close();
    }
  });

  // The generation this test started, read off the invoke response.
  let startedInvocation: string | null = null;
  test.beforeEach(({ page }) => {
    startedInvocation = null;
    page.on('response', (response) => {
      if (response.request().method() !== 'POST' || !response.url().endsWith(INVOKE_PATH)) return;
      void response
        .json()
        .then((body: { invocation_id?: string; data?: { invocation_id?: string } }) => {
          startedInvocation = body.invocation_id ?? body.data?.invocation_id ?? null;
        })
        .catch(() => undefined);
    });
  });
  test.afterEach(async ({ page }, testInfo) => {
    if (startedInvocation === null || testInfo.status === testInfo.expectedStatus) return;
    // A failed test can leave its run going; finished, it would land a wiki
    // the next attempt trips over. Stopped, it lands nothing.
    await page.request.delete(
      `${BASE_URL}/api/v2/deepwiki/invocations/${SEEDED.projectId}/wikis/generate_wiki/${startedInvocation}`,
      { failOnStatusCode: false },
    );
  });

  test('DWIKI-010: toolkit settings are edited and saved, and a bad draft is refused against the field', async ({
    page,
  }) => {
    await openDeepWiki(page, TOOLKIT_PATH);
    await pickHeaderMenu(page, 'wiki-settings-toggle');
    await expect(page.getByTestId('wiki-settings-panel')).toBeVisible();
    // The raw editor sits under the form, in "Advanced JSON" (issue 3994 L8).
    await openAdvancedJson(page);

    // The refusal names the FIELD, not the document: a draft with no repository
    // is reported as it is typed, and Save is disabled until it is fixed — so
    // there is no click here. (A click was a race: on a fast machine it landed
    // inside the editor's 30ms debounce and hit a still-enabled button; on the
    // CI runner Playwright waited two minutes for a button that stays disabled.)
    await replaceEditorText(page, JSON.stringify({ branch: 'main', llm_model: 'gpt-4o-mini', code_toolkit: testGuid(9010) }));
    await expect(page.getByTestId('wiki-settings-problem')).toHaveAttribute('data-field', 'repository');
    await expect(page.getByTestId('wiki-settings-save')).toBeDisabled();
    await expect(page.getByTestId('wiki-settings-saved')).toHaveCount(0);

    // A good draft saves, and survives a reload — it was PUT, not kept in memory.
    const settings = {
      repository: SEEDED.mutable.repository,
      branch: 'main',
      llm_model: 'gpt-4o-mini',
      code_toolkit: testGuid(9010),
      planner_type: 'cluster',
    };
    await replaceEditorText(page, JSON.stringify(settings, null, 2));
    await page.getByTestId('wiki-settings-save').click();
    await expect(page.getByTestId('wiki-settings-saved')).toBeVisible({ timeout: 15_000 });

    await page.reload({ waitUntil: 'networkidle' });
    await pickHeaderMenu(page, 'wiki-settings-toggle');
    await openAdvancedJson(page);
    await expect(page.locator('.cm-content').last()).toContainText('"planner_type": "cluster"');
  });

  test('DWIKI-005: generation from the empty-state hero streams progress and can be stopped', async ({ page }) => {
    await openDeepWiki(page, TOOLKIT_PATH);
    // No wiki exists for 9002 (beforeAll): the hero holds the ONE Generate,
    // names what it will read, and there is no "regenerate?" confirm.
    const hero = page.getByTestId('wiki-hero');
    await expect(hero).toHaveAttribute('data-state', 'empty', { timeout: 20_000 });
    await expect(hero.getByTestId('wiki-hero-source')).toContainText(SEEDED.mutable.repository);
    await expect(page.getByTestId('wiki-generate')).toHaveCount(1);
    await (await generateButton(page)).click();

    // The hero turns into the first run's progress, not an empty page.
    await expect(hero).toHaveAttribute('data-state', 'generating', { timeout: 20_000 });
    await expect(hero.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'running');
    await expect(hero.getByTestId('wiki-generation-headline')).toContainText('Generating');
    // The provider's progress events reach the step log verbatim (collapsed until asked).
    await expect(page.getByTestId('wiki-generation-log')).toContainText('Cloning the repository', { timeout: 20_000 });

    // Stopped: the run leaves `running`, the Stop control goes away, Generate
    // is back, and nothing landed — a cancelled run must not half-write a wiki.
    await stopGeneration(page);
    // The hero is back to its empty state, with Generate to start again, and
    // the card says the run was stopped (the cancel is not a failure).
    await expect(hero).toHaveAttribute('data-state', 'empty');
    await expect(page.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'stopped');
    await expect(page.getByTestId('wiki-generate')).toBeVisible();
    expect(await listKeys(page, SEEDED.mutable.wikiId)).toEqual([]);
  });

  test('DWIKI-006: generation state survives a page reload', async ({ page }) => {
    await openDeepWiki(page, TOOLKIT_PATH);
    await (await generateButton(page)).click();
    await expect(page.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'running', {
      timeout: 20_000,
    });

    await page.reload({ waitUntil: 'networkidle' });

    // Resumed from storage: still running, still stoppable, log still filling.
    await expect(page.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'running', {
      timeout: 20_000,
    });
    await expect(page.getByTestId('wiki-generation-stop')).toBeVisible();
    await stopGeneration(page);
  });

  test('DWIKI-005b: a completed generation LANDS in the bucket and the browser reads it', async ({ page }) => {
    // From "no wiki", whatever the test before left: its run can finish while
    // the page reloads, before Stop reaches it, and then Generate asks first.
    await clearWiki(page.request, SEEDED.mutable.wikiId);
    await openDeepWiki(page, TOOLKIT_PATH);
    await (await generateButton(page)).click();
    await expect(page.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'completed', {
      timeout: GENERATION_TIMEOUT,
    });
    await expect(page.getByTestId('wiki-generation-log')).toContainText('Uploaded 6 wiki objects');

    // What landed, read back through the API: the manifest and every page it names.
    const keys = await listKeys(page, SEEDED.mutable.wikiId);
    expect(keys).toEqual(
      expect.arrayContaining([
        `${SEEDED.mutable.wikiId}/wiki_manifest_fixture-1.json`,
        `${SEEDED.mutable.wikiId}/wiki_pages/overview/getting-started.md`,
        `${SEEDED.mutable.wikiId}/wiki_pages/architecture/request-flow.md`,
        `${SEEDED.mutable.wikiId}/wiki_pages/components/storage.md`,
      ]),
    );
    const page1 = await readObject(page, `${SEEDED.mutable.wikiId}/wiki_pages/overview/getting-started.md`);
    expect(page1.status).toBe(200);
    expect(page1.text).toContain(`Generated by the fixture runner for \`${SEEDED.mutable.repository}\``);

    // And the browser shows it without a reload: completion invalidated the wiki reads.
    await expect(page.getByText('e2e-generated wiki')).toBeVisible({ timeout: 20_000 });
    await treePage(page, 'overview/getting-started').click();
    await expect(page.getByTestId('wiki-page-content').locator('h1')).toHaveText('Getting started');
  });

  test('DWIKI-025: a regenerate runs at the foot of the page tree while the wiki stays readable', async ({ page }) => {
    await openDeepWiki(page, TOOLKIT_PATH);
    await expect(page.getByText('e2e-generated wiki')).toBeVisible({ timeout: 20_000 });

    // Over a wiki the header's split button says Regenerate; its ▾ holds the
    // planner, Skip tests and the free slots as a sentence.
    const regenerate = await generateButton(page);
    await expect(regenerate).toHaveText('Regenerate');
    await page.getByTestId('wiki-generate-options').click();
    const options = page.getByTestId('wiki-generate-popover');
    await expect(options.getByTestId('wiki-slots')).toHaveText(/^\d+ of \d+ generation slots free$/);
    await expect(options.getByTestId('wiki-generate-skip-tests')).toBeVisible();
    await page.keyboard.press('Escape');

    await regenerate.click();
    await page.getByTestId('wiki-generate-confirm').click();

    // Progress sits in the tree rail's footer, and the header primary is Stop.
    const footer = page.getByTestId('wiki-rail-footer');
    await expect(footer.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'running', {
      timeout: 20_000,
    });
    await expect(footer.getByTestId('wiki-generation-headline')).toHaveText(/^Generating · .+ · \d+:\d\d$/, {
      timeout: 20_000,
    });
    await expect(page.getByTestId('wiki-generate-stop')).toBeVisible();
    // The wiki stays readable while it regenerates.
    await treePage(page, 'architecture/request-flow').click();
    await expect(page.getByTestId('wiki-page-content').locator('h1')).toBeVisible();

    await stopGeneration(page);
    await expect(footer.getByTestId('wiki-generation-status')).toHaveAttribute('data-status', 'stopped');
    // A stopped regenerate leaves the previous version in place.
    await expect(page.getByTestId('wiki-generate')).toHaveText('Regenerate');
    expect(await listKeys(page, SEEDED.mutable.wikiId)).toContain(`${SEEDED.mutable.wikiId}/wiki_manifest_fixture-1.json`);
  });

  test('DWIKI-026: a code citation opens the cited lines in the code peek, at the wiki commit', async ({ page }, info) => {
    test.skip(info.project.name !== 'deepwiki-stack', 'needs the engine fixture: its wiki names a commit and cites code');
    await openDeepWiki(page, `${TOOLKIT_PATH}?page=${encodeURIComponent('components/storage')}`);
    const content = page.getByTestId('wiki-page-content');
    const chip = content.locator('a:has(> cite)').first();
    await expect(chip).toContainText('src/storage.py · L3–5', { timeout: 20_000 });
    // A plain click opens the peek, not the code host.
    await chip.click();
    const peek = page.getByTestId('wiki-peek');
    await expect(peek.getByTestId('wiki-peek-path')).toHaveText('src/storage.py');
    const lines = peek.getByTestId('wiki-peek-line');
    await expect(lines).toHaveCount(3, { timeout: 30_000 });
    await expect(lines.first()).toContainText('line 3 of the fixture source');
    // The ±20 lines around the range, the range still highlighted.
    await peek.getByTestId('wiki-peek-expand').click();
    // Lines 3–5 and the 20 around them, from line 1 (the fixture file has 60).
    await expect(lines).toHaveCount(25);
    await expect(peek.locator('[data-testid="wiki-peek-line"][data-cited]')).toHaveCount(3);
    await expect(peek.getByTestId('wiki-peek-open')).toHaveAttribute('href', /\/blob\/[0-9a-f]{40}\/src\/storage\.py#L3-L5$/);
    await peek.getByTestId('wiki-peek-close').click();
    await expect(peek.getByTestId('wiki-peek-line')).toHaveCount(0);
    await expect(peek.getByTestId('wiki-peek-path')).toBeHidden();
  });

  test('DWIKI-027: one page is regenerated in place, with its progress in the card', async ({ page }, info) => {
    test.skip(info.project.name !== 'deepwiki-stack', 'needs the engine fixture behind the host');
    const key = `${SEEDED.mutable.wikiId}/wiki_pages/components/storage.md`;
    await openDeepWiki(page, `${TOOLKIT_PATH}?page=${encodeURIComponent('components/storage')}`);
    await expect(page.getByTestId('wiki-page-content').locator('h1')).toHaveText('Storage', { timeout: 20_000 });
    await page.getByTestId('wiki-page-regenerate').click();
    const card = page.getByTestId('wiki-rail-footer').getByTestId('wiki-generation-status');
    await expect(card).toHaveAttribute('data-status', 'completed', { timeout: GENERATION_TIMEOUT });
    await expect(card.getByTestId('wiki-generation-headline')).toHaveText('Page regenerated');
    // The page landed under its own key, and the reader shows it without a reload.
    expect((await readObject(page, key)).text).toContain('Regenerated by the fixture runner.');
    await expect(page.getByTestId('wiki-page-content')).toContainText('Regenerated by the fixture runner.', {
      timeout: 20_000,
    });
    // The rest of the wiki is untouched.
    expect((await readObject(page, `${SEEDED.mutable.wikiId}/wiki_pages/overview/getting-started.md`)).text).toContain(
      'Generated by the fixture runner',
    );
  });

  test('DWIKI-011: a wiki and its artifacts can be deleted', async ({ page }) => {
    await openDeepWiki(page, TOOLKIT_PATH);
    await expect(page.getByText('e2e-generated wiki')).toBeVisible({ timeout: 20_000 });
    expect((await listKeys(page, SEEDED.mutable.wikiId)).length).toBeGreaterThan(0);

    await pickHeaderMenu(page, 'wiki-delete');
    await page.getByRole('dialog').getByRole('button', { name: /delete/i }).click();

    await expect(page.getByText(/No wiki has been generated/i)).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('wiki-delete-partial')).toHaveCount(0);
    await expect(page.getByTestId('wiki-delete-error')).toHaveCount(0);
    expect(await listKeys(page, SEEDED.mutable.wikiId)).toEqual([]);
  });
});
