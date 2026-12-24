import { expect, type APIRequestContext, type Locator, type Page } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';

/**
 * What scripts/e2e-stack.sh seeds for these journeys (project 90200).
 *
 * Toolkit 9001 is READ-ONLY across the suite: DWIKI-001–003 list and read
 * it, the quick-fix and edit journeys change one page and put it back.
 * Toolkit 9002 is the one that gets generated, re-configured and deleted;
 * its repository differs so the wiki it produces never overlaps the seeded
 * one. Spec files run in any order and in parallel.
 */
export const SEEDED = {
  projectId: '00090200-0000-4000-8001-000000000000',
  projectName: 'e2e-deepwiki',
  bucket: 'wiki-artifacts',
  readOnly: {
    toolkitId: '00009001-0000-4000-8001-000000000000',
    wikiId: 'acme--e2e-service--main',
    wikiTitle: 'E2E Service Wiki',
    repository: 'acme/e2e-service',
    page: 'wiki_pages/architecture/router.md',
    /** The page's id in the tree and in `?page=`: its path under wiki_pages/, without `.md`. */
    pageId: 'architecture/router',
    pageHeading: 'Router',
    brokenPage: 'wiki_pages/architecture/request-flow.md',
    brokenPageId: 'architecture/request-flow',
    /** Every citation form, a `# From:` code block and a diagram that parses (issues 3986, 3987). */
    citedPageId: 'architecture/components',
    /** The manifest's `commit_hash`: every code link is pinned to it. */
    commit: '0123456789abcdef0123456789abcdef01234567',
  },
  mutable: {
    toolkitId: '00009002-0000-4000-8001-000000000000',
    wikiId: 'acme--e2e-generated--main',
    repository: 'acme/e2e-generated',
  },
} as const;

export const ERROR_BOUNDARY_TEXT = /something went wrong|unexpected error/i;
// 404 as a whole number: a test's own text can hold a timestamp with these digits.
export const NOT_FOUND_TEXT = /not found|\b404\b/i;

/** Opens a DeepWiki route with project 90200 selected, and asserts the shell did not fall over. */
export async function openDeepWiki(page: Page, path: string): Promise<void> {
  await page.addInitScript(
    ([id, name]) => {
      localStorage.setItem('el.project.id', id);
      localStorage.setItem('el.project.name', name);
      sessionStorage.setItem('el.project.id', id);
      sessionStorage.setItem('el.project.name', name);
    },
    [SEEDED.projectId, SEEDED.projectName] as const,
  );
  await page.goto(`${BASE_URL}${path}`, { waitUntil: 'domcontentloaded' });
  await page.waitForURL((url) => url.origin === new URL(BASE_URL).origin, { timeout: 30_000 });
  await page.waitForLoadState('networkidle');
  await expect(page.getByText(NOT_FOUND_TEXT)).toHaveCount(0);
  await expect(page.getByText(ERROR_BOUNDARY_TEXT)).toHaveCount(0);
}

/** A page's row in the wiki's page tree, by its id (issue 3984). */
export function treePage(page: Page, pageId: string): Locator {
  return page.locator(`[data-testid="wiki-tree-page"][data-page-id="${pageId}"]`);
}

/** Picks an item from the wiki header's ⋮ menu (Settings, Copy link, Delete wiki). */
export async function pickHeaderMenu(page: Page, testId: string): Promise<void> {
  await page.getByTestId('wiki-header-menu').click();
  await page.getByTestId(testId).click();
}

/**
 * The Generate split button (issue 3989), once the listing has answered: in
 * the header over a wiki, in the hero when there is none. Before the listing
 * answers no Generate is offered at all — "no wiki" would skip the
 * regenerate confirmation.
 */
export async function generateButton(page: Page): Promise<Locator> {
  await expect(page.getByTestId('wiki-header-meta').or(page.getByText(/No wiki has been generated/i))).toBeVisible({
    timeout: 20_000,
  });
  const button = page.getByTestId('wiki-generate');
  await expect(button).toBeEnabled({ timeout: 20_000 });
  return button;
}

/** Stops the run from its progress card (the hero's, or the tree's), and waits for it to leave `running`. */
export async function stopGeneration(page: Page): Promise<void> {
  await page.getByTestId('wiki-generation-stop').click();
  await expect(page.getByTestId('wiki-generation-status')).not.toHaveAttribute('data-status', 'running', {
    timeout: 20_000,
  });
  await expect(page.getByTestId('wiki-generation-stop')).toHaveCount(0);
}

/** The artifact object route the wiki browser reads pages from — used to verify what LANDED, not what the screen says. */
export function objectUrl(key: string): string {
  return `${BASE_URL}/api/v2/artifacts/objects/${SEEDED.projectId}/${SEEDED.bucket}/${key}`;
}

/** Reads one wiki object through the API with the page's own session. */
export async function readObject(page: Page, key: string): Promise<{ status: number; text: string }> {
  const response = await page.request.get(objectUrl(key));
  return { status: response.status(), text: await response.text() };
}

/**
 * Lists the keys under a wiki id, the way DeleteWikiButton does. `limit`
 * is the listing's page size: a wiki generated from a real repository can
 * hold more than the default 200 objects.
 */
export async function listKeys(client: Page | APIRequestContext, wikiId: string, limit = 200): Promise<string[]> {
  const request = 'request' in client ? client.request : client;
  const response = await request.get(
    `${BASE_URL}/api/v2/artifacts/objects/${SEEDED.projectId}/${SEEDED.bucket}?prefix=${encodeURIComponent(wikiId + '/')}&limit=${limit}`,
  );
  if (response.status() === 404) return [];
  expect(response.ok(), `listing ${wikiId}: ${response.status()}`).toBe(true);
  const body = (await response.json()) as { items?: { key: string }[]; objects?: { key: string }[] };
  return (body.items ?? body.objects ?? []).map((o) => o.key);
}

/**
 * Deletes every object under a wiki id, the way DeleteWikiButton does (one
 * `:batchDelete`), and asserts nothing is left. For journeys that must start
 * from "no wiki" even when an earlier attempt of the same file generated one.
 */
export async function clearWiki(request: APIRequestContext, wikiId: string): Promise<void> {
  const keys = await listKeys(request, wikiId);
  if (keys.length > 0) {
    const response = await request.post(
      `${BASE_URL}/api/v2/artifacts/objects/${SEEDED.projectId}/${SEEDED.bucket}:batchDelete`,
      { data: { keys }, failOnStatusCode: false },
    );
    expect(response.ok(), `deleting ${wikiId}: ${response.status()} ${await response.text()}`).toBe(true);
  }
  expect(await listKeys(request, wikiId)).toEqual([]);
}

/**
 * Opens the settings panel's "Advanced JSON" section (issue 3994 L8), where
 * the raw editor now sits under the form. Idempotent: an open section stays
 * open.
 */
export async function openAdvancedJson(page: Page): Promise<void> {
  const summary = page.getByTestId('wiki-settings-advanced').getByRole('button', { name: 'Advanced JSON' });
  if ((await summary.getAttribute('aria-expanded')) !== 'true') await summary.click();
  await expect(page.getByTestId('wiki-settings-panel').locator('.cm-content')).toBeVisible();
}

/**
 * Types into a CodeMirror editor. `insertText` is one transaction carrying
 * the exact text, so bracket auto-closing never interleaves with it.
 */
export async function replaceEditorText(page: Page, text: string): Promise<void> {
  const content = page.locator('.cm-content').last();
  await content.click();
  await page.keyboard.press(process.platform === 'darwin' ? 'Meta+A' : 'Control+A');
  await page.keyboard.press('Backspace');
  await page.keyboard.insertText(text);
}
