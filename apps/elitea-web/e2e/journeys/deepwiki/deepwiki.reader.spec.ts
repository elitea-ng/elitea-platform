/**
 * Journeys DWIKI-021/022: the wiki reader (issue 3986) and the diagram
 * viewport (issue 3987), on the seeded `architecture/components` page
 * (scripts/e2e-stack.sh), which carries every citation form the engine writes,
 * a code block with a `# From:` header, a fenced `#` line that is not a
 * heading, and a diagram that parses.
 *
 * WHAT A CHIP CLICK PROVES. The chip opens the code host in a new tab, pinned
 * to the manifest's `commit_hash` and the cited lines. This stack has no
 * route to github.com, so the host is answered by a stub: the assertion is the
 * URL the product opened, which is the product's whole contribution.
 *
 * THE COPIED LINK is observed at `navigator.clipboard.writeText` (see
 * chat.messageActions.spec.ts for why the real clipboard is not read: its
 * permissions are Chromium-only), and then OPENED, so "a working deep link" is
 * a link that lands on its heading, not a string that looks like one.
 */
import { expect, test, type Page } from '@playwright/test';

import { STORAGE_STATE } from '../../../playwright.config';
import { openDeepWiki, SEEDED as FIXTURE } from './helpers';

const SEEDED = FIXTURE.readOnly;
const PAGE_PATH = `/app/deepwiki/${SEEDED.toolkitId}?page=${encodeURIComponent(SEEDED.citedPageId)}`;

interface ClipboardWindow {
  __wikiClipboardWrites?: string[];
}

/** Records every `navigator.clipboard.writeText` argument (a platform stub, not an app one). */
async function recordClipboardWrites(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const target = window as unknown as ClipboardWindow;
    target.__wikiClipboardWrites = [];
    Object.defineProperty(Navigator.prototype, 'clipboard', {
      configurable: true,
      get: () => ({
        writeText: (text: string) => {
          (window as unknown as ClipboardWindow).__wikiClipboardWrites?.push(text);
          return Promise.resolve();
        },
      }),
    });
  });
}

async function clipboardWrites(page: Page): Promise<readonly string[]> {
  return page.evaluate(() => (window as unknown as ClipboardWindow).__wikiClipboardWrites ?? []);
}

test.describe('DeepWiki reader', () => {
  test.use({ storageState: STORAGE_STATE.member, viewport: { width: 1440, height: 900 } });

  test('DWIKI-021: citation chips open the cited lines; the contents and copied links land on headings', async ({
    page,
    context,
  }) => {
    await context.route('https://github.com/**', (route) =>
      route.fulfill({ status: 200, contentType: 'text/html', body: '<title>code host</title>' }),
    );
    await recordClipboardWrites(page);
    await openDeepWiki(page, PAGE_PATH);

    const content = page.getByTestId('wiki-page-content');
    await expect(content.locator('h1')).toHaveText('Components', { timeout: 20_000 });

    // No marker reaches the screen as text, and none is lost: three chips in
    // the prose, and the code block's `# From:` header as the chip above it.
    await expect(content).not.toContainText('code_source');
    await expect(content).not.toContainText('document_source');
    await expect(content).not.toContainText('From:');
    await expect(content.locator('cite')).toHaveCount(3);
    await expect(page.getByTestId('wiki-code-source')).toContainText('internal/api/router.go · L20–28');

    // The first chip: `Router` (L12-L40) in router.go, at the wiki's commit.
    // A plain click opens the code peek (issue 3994 L1, DWIKI-026); a
    // modified click is the browser's, and opens the code host.
    const chip = content.locator('a:has(> cite)').first();
    await expect(chip).toContainText('internal/api/router.go · L12–40');
    const [popup] = await Promise.all([context.waitForEvent('page'), chip.click({ modifiers: ['ControlOrMeta'] })]);
    await expect(popup).toHaveURL(
      `https://github.com/acme/e2e-service/blob/${SEEDED.commit}/internal/api/router.go#L12-L40`,
    );
    await popup.close();

    // "Relevant source files": the three distinct files the page cites.
    await page.getByTestId('wiki-source-files-toggle').click();
    await expect(page.getByTestId('wiki-source-files').getByTestId('wiki-citation-chip')).toHaveCount(3);

    // The contents: H2 and H3 only, nothing from the fenced `# Not a heading`.
    const toc = page.getByTestId('wiki-toc');
    await expect(toc.getByTestId('wiki-toc-entry')).toHaveText([
      'Request handling',
      'Middleware',
      'Request diagram',
      'Storage',
    ]);
    await toc.getByText('Storage', { exact: true }).click();
    await expect(page).toHaveURL(/#storage$/);
    await expect(content.locator('h2#storage')).toBeInViewport();

    // Copy a heading's link, then open it: it lands on that heading.
    const heading = content.locator('h3#middleware');
    await heading.hover();
    await heading.getByTestId('markdown-heading-copy-link').click();
    await expect.poll(() => clipboardWrites(page)).toHaveLength(1);
    const [link] = await clipboardWrites(page);
    expect(link).toMatch(/[?&]page=architecture%2Fcomponents#middleware$/);
    await page.goto(link ?? '', { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('wiki-page-content').locator('h3#middleware')).toBeInViewport({ timeout: 20_000 });
  });

  test('DWIKI-022: a diagram zooms, fits and opens fullscreen', async ({ page }) => {
    await openDeepWiki(page, PAGE_PATH);
    const diagram = page.getByTestId('wiki-diagram');
    // The rendered diagram itself, not the toolbar's icon SVGs.
    await expect(diagram.getByTestId('diagram-content').getByRole('figure')).toBeVisible({ timeout: 30_000 });
    await expect(page.getByTestId('diagram-zoom-level').first()).toHaveText('100%');

    await diagram.getByTestId('diagram-zoom-in').click();
    await expect(diagram).toHaveAttribute('data-scale', '1.20');

    // Keys work while the viewport has focus.
    await diagram.getByTestId('diagram-viewport').focus();
    await page.keyboard.press('+');
    await expect(diagram).toHaveAttribute('data-scale', '1.44');
    await page.keyboard.press('0');
    await expect(diagram).toHaveAttribute('data-scale', '1.00');

    // Fullscreen opens in a dialog with the same toolbar; Esc closes it.
    await diagram.getByTestId('diagram-fullscreen').click();
    const full = page.getByTestId('diagram-viewport-fullscreen');
    await expect(full.getByTestId('diagram-content').getByRole('figure')).toBeVisible({ timeout: 30_000 });
    await expect(full.getByTestId('diagram-zoom-in')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(full).toHaveCount(0);
  });
});
