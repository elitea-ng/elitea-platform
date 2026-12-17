/**
 * DWIKI-024: the wiki search palette (issue 3988) on the read-only toolkit
 * 9001's seeded wiki (scripts/e2e-stack.sh). Search runs in the browser over
 * the open version's pages: titles fuzzy, content through an inverted index
 * in a Web Worker. A content hit opens its page AT the heading — the URL
 * carries the heading's slug, the heading is on screen and flashes, and the
 * searched words are highlighted in the page. A query with no answer hands
 * over to Ask, which opens the wiki chat with the question already typed.
 *
 * Read-only: nothing here writes, so it runs in parallel with the rest.
 */
import { expect, test } from '@playwright/test';

import { STORAGE_STATE } from '../../../playwright.config';
import { openDeepWiki, SEEDED as FIXTURE } from './helpers';

const SEEDED = FIXTURE.readOnly;
const WIKI_PATH = `/app/deepwiki/${SEEDED.toolkitId}`;

test.describe('DeepWiki search', () => {
  test.use({ storageState: STORAGE_STATE.member, viewport: { width: 1440, height: 900 } });

  test('DWIKI-024: ⌘K finds a page and a passage, jumps to the heading, and hands an unanswered query to Ask', async ({
    page,
  }) => {
    await openDeepWiki(page, WIKI_PATH);
    await expect(page.getByTestId('wiki-header-meta')).toBeVisible({ timeout: 20_000 });

    // ⌘K (Ctrl+K off macOS) opens the palette with the field focused.
    await page.keyboard.press('ControlOrMeta+k');
    const palette = page.getByTestId('wiki-search-palette');
    await expect(palette).toBeVisible();
    const input = page.getByTestId('wiki-search-input');
    await expect(input).toBeFocused();

    // A title match is grouped under Pages.
    await input.fill('compon');
    await expect(palette.getByTestId('wiki-search-page-result').first()).toContainText('Components');

    // A passage: the content hit shows where it sits and the matched words.
    await input.fill('middleware chain');
    const hit = palette.getByTestId('wiki-search-content-result').first();
    await expect(hit).toBeVisible({ timeout: 20_000 });
    await expect(hit.getByTestId('wiki-search-path')).toContainText('Components');
    await expect(hit.getByTestId('wiki-search-path')).toContainText('Middleware');
    await expect(hit.getByTestId('wiki-search-snippet').locator('mark').first()).toHaveText(/middleware/i);

    // Enter opens the first row: the page, at the heading, in two keystrokes
    // after the query (no page is titled "middleware chain").
    await input.press('Enter');
    await expect(palette).toHaveCount(0);
    await expect(page).toHaveURL(/[?&]page=architecture%2Fcomponents#middleware$/);
    const heading = page.getByTestId('wiki-page-content').locator('h3#middleware');
    await expect(heading).toBeInViewport({ timeout: 20_000 });
    await expect(heading).toHaveAttribute('data-wiki-flash', 'true');
    // The searched words are highlighted in the page, without rewriting it.
    await expect
      .poll(() => page.evaluate(() => (CSS as unknown as { highlights?: Map<string, unknown> }).highlights?.has('wiki-search-term')))
      .toBe(true);

    // No answer in the wiki: Ask is the only row, scoped to the open page
    // (opened after a click in the reader, which focuses nothing), and
    // ⌘Enter opens the chat with it typed.
    await heading.click();
    await page.keyboard.press('ControlOrMeta+k');
    await input.fill('who approves production releases');
    const ask = palette.getByTestId('wiki-search-ask');
    await expect(ask).toHaveText('Ask about Components: who approves production releases');
    await expect(palette.getByTestId('wiki-search-content-result')).toHaveCount(0);
    await input.press('ControlOrMeta+Enter');
    await expect(page.getByTestId('wiki-chat-drawer')).toBeVisible();
    await expect(page.getByLabel('Question')).toHaveValue('who approves production releases');
  });
});
