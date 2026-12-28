/**
 * DWIKI-026 — the reader's tools from issue 3994 (R5b): compare two versions,
 * the server's section and symbol hits in ⌘K, and the settings form.
 *
 * ITS OWN TOOLKIT AND WIKI. Toolkit 9003 (scripts/e2e-stack.sh) is seeded
 * with no objects; each test that needs a wiki writes TWO versions of
 * `acme--e2e-compare--main` through the artifacts API and deletes them after.
 * The read-only wiki 9001 has one version that other journeys and the visual
 * baselines read, and 9002 is the one the generation journeys regenerate, so
 * neither can hold a second version for a comparison.
 *
 * SERVER HITS COME FROM THE FIXTURE ENGINE. `search_wiki` answers one section
 * of `overview/getting-started` and `search_symbols` one symbol, `Router` in
 * `internal/api/router.go` lines 12–40, whatever the query (the host's
 * fixture runner). The newer version here holds that page, so the section is
 * one this wiki has and its row is shown; a query the page's text does not
 * contain keeps the local index out of it.
 *
 * THE LATENCY IS RECORDED. The server group's label carries how long the
 * invoke-then-poll took (`data-latency-ms`); it is attached to the report as
 * an annotation, the measurement the palette's debounce rests on.
 *
 * `deepwiki-stack` only: the `wikis_query` facade path needs the full
 * standalone stack (PROVIDER_BACKED_JOURNEYS).
 */
import { expect, test, type APIRequestContext, type Page } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { SEEDED, clearWiki, openDeepWiki, openAdvancedJson, pickHeaderMenu, treePage } from './helpers';
import { testGuid } from '../../../scripts/lib/test-guids.mjs';

const TOOLKIT_ID = testGuid(9003);
const WIKI_ID = 'acme--e2e-compare--main';
const WIKI_PATH = `/app/deepwiki/${TOOLKIT_ID}`;
const COMMIT = 'fedcba9876543210fedcba9876543210fedcba98';

const ROUTER_V1 = '# Router\n\nThe router is in router.go.\n';
const ROUTER_V2 = '# Router\n\nThe router is assembled in router.go.\n';

interface SeedPage {
  readonly path: string;
  readonly title: string;
  readonly section: string;
  readonly body: string;
}

function manifest(version: string, createdAt: string, pages: readonly SeedPage[]) {
  return {
    schema_version: 3,
    wiki_id: WIKI_ID,
    wiki_title: 'E2E Compare Wiki',
    wiki_version_id: version,
    created_at: createdAt,
    canonical_repo_identifier: 'acme/e2e-compare',
    repository: 'acme/e2e-compare',
    branch: 'main',
    provider_type: 'github',
    commit_hash: COMMIT,
    pages: pages.map((page, order) => ({
      key: `${WIKI_ID}/versions/${version}/wiki_pages/${page.path}.md`,
      kind: 'page',
      title: page.title,
      section: page.section,
      section_title: page.section === 'architecture' ? 'Architecture' : 'Overview',
      order,
      status: 'ok',
    })),
  };
}

const V1_PAGES: readonly SeedPage[] = [
  { path: 'architecture/router', title: 'Router', section: 'architecture', body: ROUTER_V1 },
  { path: 'architecture/legacy', title: 'Legacy', section: 'architecture', body: '# Legacy\n\nGone in the next run.\n' },
];
const V2_PAGES: readonly SeedPage[] = [
  { path: 'architecture/router', title: 'Router', section: 'architecture', body: ROUTER_V2 },
  { path: 'overview/getting-started', title: 'Getting started', section: 'overview', body: '# Getting started\n\nFixture section.\n' },
];

async function upload(request: APIRequestContext, key: string, body: string, mimeType: string): Promise<void> {
  const response = await request.post(`${BASE_URL}/api/v2/artifacts/objects/${SEEDED.projectId}/${SEEDED.bucket}?overwrite=true`, {
    multipart: { file: { name: key, mimeType, buffer: Buffer.from(body) } },
  });
  expect([200, 201], `uploading ${key}: ${response.status()} ${await response.text()}`).toContain(response.status());
}

/** Two versions of the compare wiki: v1 (Dec 1) and v2 (Dec 10). */
async function seedTwoVersions(request: APIRequestContext): Promise<void> {
  await clearWiki(request, WIKI_ID);
  for (const [version, createdAt, pages] of [
    ['1', '2026-12-01T10:00:00Z', V1_PAGES],
    ['2', '2026-12-10T10:00:00Z', V2_PAGES],
  ] as const) {
    for (const page of pages) {
      await upload(request, `${WIKI_ID}/versions/${version}/wiki_pages/${page.path}.md`, page.body, 'text/markdown');
    }
    await upload(request, `${WIKI_ID}/wiki_manifest_${version}.json`, JSON.stringify(manifest(version, createdAt, pages)), 'application/json');
  }
}

async function openWiki(page: Page): Promise<void> {
  await openDeepWiki(page, WIKI_PATH);
  await expect(page.getByTestId('wiki-header-meta')).toBeVisible({ timeout: 20_000 });
}

test.describe('DeepWiki reader tools (issue 3994 R5b)', () => {
  test.use({ storageState: STORAGE_STATE.member, viewport: { width: 1440, height: 900 } });
  test.setTimeout(180_000);

  test.afterEach(async ({ request }) => {
    await clearWiki(request, WIKI_ID);
  });

  test('DWIKI-026a: "Compare with…" lists what the newer version changed and shows a page diff', async ({ page, request }) => {
    await seedTwoVersions(request);
    await openWiki(page);
    await page.getByTestId('wiki-version-picker').click();
    await page.getByTestId('wiki-version-compare').click();

    const dialog = page.getByTestId('wiki-compare-dialog');
    await expect(dialog).toBeVisible();
    await expect(dialog.getByTestId('wiki-compare-summary')).toContainText('1 added · 1 removed · 1 changed · 0 unchanged', {
      timeout: 20_000,
    });
    const rows = dialog.getByTestId('wiki-compare-page');
    await expect(rows).toHaveCount(3);
    await expect(dialog.locator('[data-testid="wiki-compare-page"][data-status="changed"]')).toHaveAttribute('data-page-id', 'architecture/router');
    await expect(dialog.locator('[data-testid="wiki-compare-page"][data-status="added"]')).toHaveAttribute('data-page-id', 'overview/getting-started');
    await expect(dialog.locator('[data-testid="wiki-compare-page"][data-status="removed"]')).toHaveAttribute('data-page-id', 'architecture/legacy');

    await dialog.locator('[data-testid="wiki-compare-page"][data-status="changed"]').click();
    const diff = dialog.getByTestId('wiki-compare-diff');
    await expect(diff.locator('[data-diff-kind="removed"]')).toContainText('The router is in router.go.');
    await expect(diff.locator('[data-diff-kind="added"]')).toContainText('The router is assembled in router.go.');
  });

  test('DWIKI-026b: ⌘K adds the server index and symbol hits, labelled, and a symbol opens its code in the peek', async ({ page, request }) => {
    await seedTwoVersions(request);
    await openWiki(page);
    await expect(treePage(page, 'overview/getting-started')).toBeVisible();

    await page.keyboard.press('ControlOrMeta+k');
    const palette = page.getByTestId('wiki-search-palette');
    const input = page.getByTestId('wiki-search-input');
    await expect(input).toBeFocused();
    const typed = Date.now();
    await input.fill('deployment pipeline');

    const server = palette.getByTestId('wiki-search-server-result');
    await expect(server).toBeVisible({ timeout: 20_000 });
    const shown = Date.now() - typed;
    await expect(palette.getByTestId('wiki-search-group-server')).toHaveText('From the search index');
    await expect(server.getByTestId('wiki-search-server-tag')).toHaveText('Search index');
    await expect(server.getByTestId('wiki-search-path')).toContainText('Getting started');
    const symbol = palette.getByTestId('wiki-search-symbol-result');
    await expect(symbol).toContainText('Router · class');
    await expect(symbol.getByTestId('wiki-search-symbol-path')).toHaveText('internal/api/router.go · L12–40');
    // Ask stays last.
    await expect(palette.getByTestId('wiki-search-results').getByRole('button').last()).toHaveAttribute('data-testid', 'wiki-search-ask');

    const latency = await palette.getByTestId('wiki-search-group-server').getAttribute('data-latency-ms');
    expect(latency, 'the server group carries its round trip').toMatch(/^\d+$/);
    test.info().annotations.push({
      type: 'wiki-search-latency',
      description: `invoke-then-poll ${String(latency)} ms; typed to server row ${String(shown)} ms (300 ms debounce included)`,
    });

    // A symbol opens in the code peek (the owner's L4 decision), read at the
    // wiki's commit by the engine's read_source, its lines highlighted; the
    // code host is one link away.
    await symbol.click();
    await expect(palette).toHaveCount(0);
    const peek = page.getByTestId('wiki-peek');
    await expect(peek.getByTestId('wiki-peek-path')).toHaveText('internal/api/router.go');
    const cited = peek.locator('[data-testid="wiki-peek-line"][data-cited]');
    await expect(cited).toHaveCount(29, { timeout: 20_000 });
    await expect(cited.first()).toContainText('line 12 of the fixture source');
    await expect(cited.last()).toContainText('line 40 of the fixture source');
    await expect(peek.getByTestId('wiki-peek-open')).toHaveAttribute(
      'href',
      `https://github.com/acme/e2e-compare/blob/${COMMIT}/internal/api/router.go#L12-L40`,
    );
    await peek.getByTestId('wiki-peek-close').click();
    await expect(peek.getByTestId('wiki-peek-line')).toHaveCount(0);

    // A server section opens its page at its heading.
    await page.keyboard.press('ControlOrMeta+k');
    await input.fill('deployment pipeline');
    await palette.getByTestId('wiki-search-server-result').click();
    await expect(page).toHaveURL(/[?&]page=overview%2Fgetting-started#getting-started$/);
  });

  test('DWIKI-026c: the settings form and Advanced JSON edit one document, and Save keeps it', async ({ page, request }) => {
    const toolkitUrl = `${BASE_URL}/api/v2/elitea_core/tool/prompt_lib/${SEEDED.projectId}/${TOOLKIT_ID}`;
    const original = (await (await request.get(toolkitUrl)).json()) as Record<string, unknown>;
    try {
      await openDeepWiki(page, WIKI_PATH);
      await pickHeaderMenu(page, 'wiki-settings-toggle');
      const panel = page.getByTestId('wiki-settings-panel');
      await expect(panel.getByTestId('wiki-settings-repository')).toHaveValue('acme/e2e-compare');

      // A field edit lands in the JSON.
      await panel.getByTestId('wiki-settings-branch').fill('release');
      await panel.getByRole('button', { name: 'Agentic' }).click();
      await openAdvancedJson(page);
      await expect(panel.locator('.cm-content')).toContainText('"branch": "release"');
      await expect(panel.locator('.cm-content')).toContainText('"planner_type": "deepagents"');

      // Saved, and read back after the drawer is opened again.
      await panel.getByTestId('wiki-settings-save').click();
      await expect(panel.getByTestId('wiki-settings-saved')).toBeVisible({ timeout: 15_000 });
      await page.reload();
      await pickHeaderMenu(page, 'wiki-settings-toggle');
      await expect(page.getByTestId('wiki-settings-branch')).toHaveValue('release');
      await expect(page.getByRole('button', { name: 'Agentic' })).toHaveAttribute('aria-pressed', 'true');
    } finally {
      await request.put(toolkitUrl, { data: original }).catch(() => undefined);
    }
  });
});
