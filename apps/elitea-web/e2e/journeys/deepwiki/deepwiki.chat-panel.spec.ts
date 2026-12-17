/**
 * The wiki chat panel (issue 3990): docked beside the reader and on its own
 * full-height page, about the whole wiki or one page, with a model choice,
 * and with saved sessions the URL can resume.
 *
 * DWIKI-030 — "Ask about this page" docks the chat beside the reader, scoped
 *             to the page: the page goes out as `context_paths`, and the
 *             server resolves it to its text.
 * DWIKI-031 — the full-height page asks about the whole wiki (no page
 *             attached) with the model chosen in the picker in the body.
 * DWIKI-032 — a conversation on the full-height page is in the URL, and a
 *             reload, or a browser that never held it, resumes it.
 *
 * The fixture `ask` echoes the question it was handed (`run/fixture.go`), so
 * the answer is a window onto what the engine received. These run on the
 * ordinary E2E projects, whose facade composes the same fixture runner.
 */
import { expect, test, type Page, type Request } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { SEEDED, openDeepWiki } from './helpers';

/** The model the seed puts in project 90200's catalogue (`e2e-deepwiki-model-llm`). */
const CATALOGUE_MODEL = 'E2E-DEEPWIKI-MODEL';

/** Every chat invocation's tool parameters, in the order sent. */
function recordInvocations(page: Page): Record<string, unknown>[] {
  const sent: Record<string, unknown>[] = [];
  page.on('request', (request: Request) => {
    if (request.method() !== 'POST') return;
    const url = request.url();
    if (!url.includes('/api/v2/deepwiki/tools/') || !url.endsWith('/invoke')) return;
    const body = request.postDataJSON() as { parameters?: Record<string, unknown> } | null;
    sent.push(body?.parameters ?? {});
  });
  return sent;
}

/**
 * A fresh conversation key per test: without one the chat adopts another
 * worker's latest conversation. AT MOST 64 CHARACTERS: elitea-main files no
 * turn under a longer key (chathistory's maxChatKeyLength), so a longer one
 * left DWIKI-032 with a conversation the server never stored.
 */
test.beforeEach(async ({ page }, testInfo) => {
  const key = `dwp-${testInfo.testId.slice(0, 20)}-${String(testInfo.retry)}-${String(Date.now())}`;
  await page.addInitScript(
    ([project, toolkit, value]) => {
      localStorage.setItem(`el.deepwiki.chat.conversation.${project}.${toolkit}`, value);
    },
    [SEEDED.projectId, SEEDED.readOnly.toolkitId, key] as const,
  );
});

test.describe('DeepWiki chat panel', () => {
  test.setTimeout(120_000);
  test.use({ storageState: STORAGE_STATE.member });

  test('DWIKI-030: "Ask about this page" docks the chat beside the reader, scoped to the page', async ({ page }) => {
    const sent = recordInvocations(page);
    await openDeepWiki(page, `/app/deepwiki/${SEEDED.readOnly.toolkitId}?page=${SEEDED.readOnly.pageId}`);
    await expect(page.getByRole('heading', { level: 1, name: SEEDED.readOnly.pageHeading })).toBeVisible({
      timeout: 30_000,
    });

    const askBox = page.getByTestId('wiki-ask-page');
    await expect(askBox).toBeVisible();
    // The page's one H2 is the suggestion.
    await askBox.getByTestId('wiki-ask-suggestion').filter({ hasText: 'Explain Notes' }).click();

    const drawer = page.getByTestId('wiki-chat-drawer');
    await expect(drawer).toBeVisible();
    // DOCKED: the page is still there beside it, and the contents rail made room.
    await expect(page.getByTestId('wiki-reader')).toBeVisible();
    await expect(page.getByTestId('wiki-toc')).toHaveCount(0);
    await expect(drawer.getByTestId('wiki-chat-scope')).toHaveAttribute('data-scope', 'page');
    await expect(drawer.getByTestId('wiki-chat-input')).toHaveValue('Explain Notes');

    await drawer.getByRole('button', { name: 'Send' }).click();
    const answer = drawer.getByTestId('wiki-chat-answer').last();
    // The page's TEXT, which only the server's resolve of `context_paths` can supply.
    await expect(answer).toContainText('The HTTP router is assembled in', { timeout: 60_000 });
    await expect(answer).toContainText('Current question: Explain Notes');
    expect(sent[0]?.['context_paths']).toEqual([SEEDED.readOnly.page]);
    await expect(drawer.getByTestId('wiki-chat-error')).toHaveCount(0);
  });

  test('DWIKI-031: the full-height page asks about the whole wiki with the chosen model', async ({ page }) => {
    const sent = recordInvocations(page);
    await openDeepWiki(page, `/app/deepwiki/${SEEDED.readOnly.toolkitId}/ask`);
    const panel = page.getByTestId('wiki-chat-full');
    await expect(panel).toBeVisible({ timeout: 30_000 });
    await expect(panel.getByTestId('wiki-chat-scope')).toHaveAttribute('data-scope', 'wiki');

    const picker = panel.getByTestId('wiki-chat-model').getByTestId('model-selector-name');
    await expect(picker).toContainText('Default', { timeout: 30_000 });
    await picker.click();
    const chosen = page.getByRole('menuitemradio', { name: CATALOGUE_MODEL });
    await expect(chosen).toBeVisible({ timeout: 30_000 });
    await chosen.click();
    await expect(picker).toContainText(CATALOGUE_MODEL);

    const question = 'How is the whole service put together?';
    await panel.getByTestId('wiki-chat-input').fill(question);
    await panel.getByRole('button', { name: 'Send' }).click();
    // An answer at all means elitea-main admitted the model against the catalogue.
    await expect(panel.getByTestId('wiki-chat-answer').last()).toContainText(`Fixture answer to: ${question}`, {
      timeout: 60_000,
    });
    expect(sent[0]?.['llm_model']).toBe(CATALOGUE_MODEL);
    expect(sent[0]).not.toHaveProperty('context_paths');
  });

  test('DWIKI-032: a saved session resumes from the URL after a reload, and in a fresh browser', async ({
    page,
    browser,
  }) => {
    await openDeepWiki(page, `/app/deepwiki/${SEEDED.readOnly.toolkitId}/ask`);
    const panel = page.getByTestId('wiki-chat-full');
    await expect(panel).toBeVisible({ timeout: 30_000 });

    const question = `Which page explains routing? ${String(Date.now())}`;
    await panel.getByTestId('wiki-chat-input').fill(question);
    await panel.getByRole('button', { name: 'Send' }).click();
    await expect(panel.getByTestId('wiki-chat-answer').last()).toContainText(`Fixture answer to: ${question}`, {
      timeout: 60_000,
    });

    // The stored conversation's id goes into the URL once the server has filed it.
    // The router JSON-quotes a string that reads as a number (`conversation=%223%22`,
    // as it does for every numeric-looking search value in this app), and reads it back.
    await expect(page).toHaveURL(/[?&]conversation=(%22)?\d+(%22)?(&|$)/, { timeout: 30_000 });
    const resumeUrl = page.url();
    const conversationId = (new URL(resumeUrl).searchParams.get('conversation') ?? '').replaceAll('"', '');

    await page.reload({ waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('wiki-chat-full').getByTestId('wiki-chat-answer').last()).toContainText(
      `Fixture answer to: ${question}`,
      { timeout: 30_000 },
    );
    await expect(
      page.locator(`[data-testid="wiki-chat-session-item"][data-conversation-id="${conversationId}"]`),
    ).toHaveAttribute('aria-current', 'page');

    // A browser that never held the conversation key: the URL alone resumes it.
    const context = await browser.newContext({ storageState: STORAGE_STATE.member });
    try {
      const other = await context.newPage();
      await openDeepWiki(other, resumeUrl.replace(BASE_URL, ''));
      await expect(other.getByTestId('wiki-chat-full').getByTestId('wiki-chat-answer').last()).toContainText(
        `Fixture answer to: ${question}`,
        { timeout: 30_000 },
      );
    } finally {
      await context.close();
    }
  });
});
