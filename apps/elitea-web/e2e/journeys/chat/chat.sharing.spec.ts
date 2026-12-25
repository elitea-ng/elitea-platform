/**
 * Sharing a conversation: publishing it inside the project, publishing it to a
 * reader with no account at all, pinning it, and the export control.
 *
 * Ported by USE CASE from the legacy suite's conversation-visibility cases
 * (make private / share with the team / make public) — no legacy file, test or
 * identifier is named here, only the behaviour.
 *
 * ─────────────────────────────────────────────────────────────────────────────
 * WHY THIS FILE EXISTS AT ALL
 * ─────────────────────────────────────────────────────────────────────────────
 * Every control it drives was already rendered, and not one of them was
 * reachable from any test. That combination is what let three of them be
 * gestures with no effect, each in a different layer, and none of the three
 * announced itself:
 *
 *  1. MAKE PUBLIC PUT `is_private: false` at a handler that read `name`,
 *     `folder_id` and `meta` and discarded everything else. The column was set
 *     TRUE by the INSERT and never written again. The confirm dialog closed,
 *     the client patched its own list, and a reload put the conversation back.
 *  2. PIN wrote `social_pins` — and the sidebar listing read
 *     `meta->>'is_pinned'`, a key nothing writes for a conversation. The row
 *     jumped to the pinned group optimistically and the next listing put it
 *     back, forever.
 *  3. EXPORT was a stub: the menu entry was disabled and its two options
 *     carried placeholder labels wired to nothing, with no server route behind
 *     either of them. It was asserted here AS a stub, so that the day it was
 *     implemented the assertion would fail and have to be rewritten rather
 *     than a missing feature going on looking like a passing suite. That day
 *     came (issue 851), and the last two tests are the rewrite: they read the
 *     document the route actually serves.
 *
 * Each of the three is also pinned by a Go integration test at the layer that
 * was wrong. What this journey adds is the only statement none of those can
 * make: that the gesture a user actually performs reaches the store — or, for
 * export, comes back as a file carrying this conversation.
 *
 * ─────────────────────────────────────────────────────────────────────────────
 * THE READER WITH NO SESSION
 * ─────────────────────────────────────────────────────────────────────────────
 * The share-by-link half is the one failure mode CI could never see, because
 * it is only visible to a SECOND person: a link that 404s for its recipient
 * looks perfect to the person who created it. The recipient is modelled with a
 * context of its own (`browser.newContext({ storageState: { cookies: [], origins: [] } })`) — not
 * by signing anything out. The suite's personas share one server-side session
 * and a logout revokes it for every worker, so a journey that ended a session
 * to prove anonymity would take the rest of the run with it.
 *
 * Every conversation here is created through the API before the UI is opened
 * and deleted through `page.request` (the browser context's session) after, and
 * every name carries `autotest_` and this file's own `-share` tag.
 */
import { test, expect } from '@playwright/test';
import type { APIRequestContext, Page, Response } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import {
  API_BASE,
  AUTOTEST_PREFIX,
  DEFAULT_PROJECT_ID,
  createConversation,
  deleteConversation,
  describeRefusal,
  PUBLISH_AUTHOR_PROJECT_NAME,
  resolvePublishAuthorProjectId,
} from '../../fixtures/api';
import { chatIds, chatPath } from '../../fixtures/chatAddress';
import { ensureProjectSelected } from '../../fixtures/project';

/** Every entity this file creates carries this suffix (concurrent-agent hygiene). */
const SUFFIX = '-share';

const FOLDERS_PATH = `${API_BASE}/elitea_core/folder/prompt_lib/${DEFAULT_PROJECT_ID}`;
const SHARE_LINKS_PATH = `${API_BASE}/elitea_core/shared_chat_links/prompt_lib/${DEFAULT_PROJECT_ID}`;

function uniqueName(tag: string): string {
  return `${AUTOTEST_PREFIX}${tag}-${Date.now()}-${Math.random().toString(36).slice(2, 8)}${SUFFIX}`;
}

/**
 * `is_private` as the SERVER holds it.
 *
 * Read from the conversation's own details route rather than from the sidebar
 * listing, so the assertion cannot be satisfied by a listing that happens to
 * carry a stale copy. Throws on a non-2xx: a refusal returned as "still
 * private" would read exactly like a publish that did not take.
 */
async function readIsPrivate(page: Page, conversationId: string, projectId = DEFAULT_PROJECT_ID): Promise<boolean> {
  const url = `${API_BASE}/elitea_core/conversation/prompt_lib/${projectId}/${conversationId}`;
  const response = await page.request.get(url);
  if (!response.ok()) {
    throw new Error(
      `readIsPrivate: GET ${url} -> ${response.status()} ${response.statusText()}${await describeRefusal(response)}`,
    );
  }
  const body = (await response.json()) as { is_private?: unknown };
  return body.is_private !== false;
}

/**
 * The ids in the sidebar's PINNED group, as the sidebar itself asks for them.
 *
 * `grouped=true` and no `limit`: this route pages each date group, never the
 * pinned one, and the question here is membership of a set the server builds.
 */
async function readPinnedIds(page: Page): Promise<readonly string[]> {
  const url = `${FOLDERS_PATH}?grouped=true`;
  const response = await page.request.get(url);
  if (!response.ok()) {
    throw new Error(
      `readPinnedIds: GET ${url} -> ${response.status()} ${response.statusText()}${await describeRefusal(response)}`,
    );
  }
  const body = (await response.json()) as { pinned?: { conversations?: readonly { id?: unknown }[] } };
  return (body.pinned?.conversations ?? []).map((conversation) => String(conversation.id ?? ''));
}

/** One share link, as its owner's listing serves it. */
interface ShareLinkRow {
  readonly id: string;
  readonly active: boolean;
  readonly access_count: number;
}

async function readShareLinks(page: Page, conversationId: string): Promise<readonly ShareLinkRow[]> {
  const url = `${SHARE_LINKS_PATH}/${conversationId}`;
  const response = await page.request.get(url);
  if (!response.ok()) {
    throw new Error(
      `readShareLinks: GET ${url} -> ${response.status()} ${response.statusText()}${await describeRefusal(response)}`,
    );
  }
  return (await response.json()) as readonly ShareLinkRow[];
}

/**
 * Opens the sidebar's "Today" group.
 *
 * Today is open by default, but the open state is remembered per viewer, so
 * this is driven off `aria-expanded` rather than assumed.
 */
async function openTodayGroup(page: Page): Promise<void> {
  const list = page.getByTestId('shell-chats');
  await expect(list).toBeVisible({ timeout: 20_000 });
  const today = list
    .getByTestId('shell-chats-group')
    .filter({ has: page.locator('.shell-group-caption', { hasText: /^Today$/ }) })
    .locator('.shell-row-main');
  await expect(today).toBeVisible({ timeout: 20_000 });
  if ((await today.getAttribute('aria-expanded')) !== 'true') await today.click();
}

/**
 * Opens one sidebar row's "⋯" menu.
 *
 * THE HOVER AND THE CLICK ARE ONE RETRIED GESTURE, deliberately. The "⋯"
 * (`shell-conversation-more`) is `visibility: hidden` until its row is
 * hovered, and the list re-orders under a resting pointer: a listing that
 * lands between the hover and the click moves this row out from under the
 * cursor and hides the button again — and a `click()` with no timeout of its
 * own would then wait for it for the whole remaining test budget.
 */
async function openRowMenu(page: Page, conversationId: string): Promise<void> {
  const row = page.locator(`[data-conversation-id="${conversationId}"]`);
  await expect(row).toBeVisible({ timeout: 20_000 });
  const menu = page.getByRole('menu');
  await expect(async () => {
    // Guarded, so a retry that only lost the visibility race does not try to
    // hover a row the open menu's own surface now covers.
    if ((await menu.count()) === 0) {
      await row.hover();
      await row.getByTestId('shell-conversation-more').click({ timeout: 5_000 });
    }
    await expect(menu).toBeVisible({ timeout: 5_000 });
  }).toPass({ timeout: 40_000 });
}

async function closeRowMenu(page: Page): Promise<void> {
  await page.keyboard.press('Escape');
  await expect(page.getByRole('menu')).toHaveCount(0, { timeout: 10_000 });
}

/**
 * Narrows the sidebar to the one conversation the test made.
 *
 * THE ROW IS FOUND BY SEARCH, not by paging (#3076). Today is a date bucket the
 * server cuts into pages, and journeys on other workers create and delete rows
 * in it while this one runs: on a busy run the new row sat past the first page
 * behind "Show more", and the list re-ordered under the menu this file drives.
 * The rail's search sends the name to the listing, so the list holds this row
 * and nothing else, and there is nothing left to page or to re-order.
 */
async function narrowRailTo(page: Page, name: string, conversationId: string): Promise<void> {
  const input = page.getByTestId('shell-chats-search-input');
  if ((await input.count()) === 0) await page.getByTestId('shell-chats-search').click();
  await expect(input).toBeVisible({ timeout: 10_000 });
  await input.fill(name);
  // The query is debounced and then travels to the server. Wait for the listing
  // that answers it: this row alone, so nothing moves from here on.
  await expect(page.locator(`[data-conversation-id="${conversationId}"]`)).toBeVisible({ timeout: 20_000 });
  await expect(page.locator('[data-conversation-id]')).toHaveCount(1, { timeout: 20_000 });
}

/** Opens the chat surface with the sidebar narrowed to one conversation, its group expanded. */
async function openChat(page: Page, found: { readonly name: string; readonly id: string }, projectName?: string): Promise<void> {
  await page.goto(BASE_URL + '/app/chat');
  if (projectName !== undefined) await ensureProjectSelected(page, projectName);
  await expect(page.getByTestId('chat-input')).toBeVisible({ timeout: 20_000 });
  await openTodayGroup(page);
  await narrowRailTo(page, found.name, found.id);
}

/**
 * Picks one export format from the row menu and returns the answer of the
 * export route that this pick made.
 *
 * THE WAIT STARTS WITH THE CLICK, in one `Promise.all` (#3076): the wait is
 * created before the gesture that triggers the request and is consumed with it,
 * so a failed click does not leave a wait behind to time out on its own later,
 * and the wait names the format it is for, so it cannot be answered by the
 * other format's request. The format entry is shown before it is clicked, so a
 * menu that did not open fails there, with its own name, and not as a 30 s
 * silence about a response.
 */
async function exportAs(page: Page, conversationId: string, option: string, format: 'md' | 'json'): Promise<Response> {
  const entry = page.getByRole('menuitem', { name: option });
  // Right after a page load the row menu can still get entries. They push Export away from under
  // the pointer, and the submenu closes, as it does when a person's pointer leaves the row.
  await expect(async () => {
    await page.getByRole('menuitem', { name: 'Export' }).click();
    await expect(entry).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 15_000 });
  const exportPath = chatPath(await chatIds(page.request, conversationId), 'conversation_export');
  const [response] = await Promise.all([
    page.waitForResponse(
      (candidate) => {
        if (candidate.request().method() !== 'GET') return false;
        return exportPath.test(candidate.url()) && new URL(candidate.url()).searchParams.get('format') === format;
      },
      { timeout: 30_000 },
    ),
    entry.click(),
  ]);
  return response;
}

async function removeConversation(request: APIRequestContext, id: string): Promise<void> {
  await deleteConversation(request, id);
}

// ─────────────────────────────────────────────────────────────────────────────
// legacy use case: a conversation's visibility — private → public
// ─────────────────────────────────────────────────────────────────────────────
test('S1: "Make public" publishes the conversation on the server, and the menu stops offering it', async ({ page }) => {
  /*
   * THE BUDGET IS THE SUM OF THE WAITS BELOW, not a round number: two full
   * loads of the chat page at 20 s each, a 20 s server poll between them, and
   * the menu waits either side. The default 30 s is smaller than that sum, so
   * the clock — not any assertion — decided the outcome, and the report named
   * the cleanup call that happened to be running when it ran out
   * (`apiRequestContext.delete`, measured on chromium).
   */
  test.setTimeout(120_000);
  const projectId = await resolvePublishAuthorProjectId(page.request);
  const name = uniqueName('public');
  const conversationId = await createConversation(page.request, name, projectId);
  try {
    expect(await readIsPrivate(page, conversationId, projectId), 'a new conversation must start private').toBe(true);

    await openChat(page, { name, id: conversationId }, PUBLISH_AUTHOR_PROJECT_NAME);
    await openRowMenu(page, conversationId);

    // The item, then its confirmation dialog.
    await page.getByRole('menuitem', { name: 'Make public' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByText('Everyone in the project can open this conversation.')).toBeVisible({ timeout: 10_000 });
    await dialog.getByRole('button', { name: 'Make public' }).click();

    // THE SERVER, not the sidebar. The client patches its own list either way,
    // so a UI-only assertion here passes on the defect this closes.
    await expect
      .poll(async () => readIsPrivate(page, conversationId, projectId), {
        timeout: 20_000,
        message: 'the conversation must be published on the server, not only in the list the client is holding',
      })
      .toBe(false);

    // And the whole chain, end to end: after a reload the SIDEBAR LISTING is
    // what tells the menu this conversation is already public, so the control
    // that publishes it is no longer offered. This fails if the listing does
    // not carry `is_private`, which is where the second half of the defect was.
    await openChat(page, { name, id: conversationId }, PUBLISH_AUTHOR_PROJECT_NAME);
    await openRowMenu(page, conversationId);
    await expect(
      page.getByRole('menuitem', { name: 'Make public' }),
      'a published conversation must not still offer "Make public"',
    ).toHaveCount(0);
    await closeRowMenu(page);
  } finally {
    await deleteConversation(page.request, conversationId, projectId);
  }
});

// ─────────────────────────────────────────────────────────────────────────────
// legacy use case: share a conversation by link, and revoke the link
// ─────────────────────────────────────────────────────────────────────────────
test('S2: a share link opens for a reader with no session, and dies when it is revoked', async ({ page, browser }) => {
  // Same arithmetic as S1's, over more waits: the owner's chat page, the
  // dialog, the reader's own context and its two page loads, and two 20 s
  // server polls.
  test.setTimeout(150_000);
  const name = uniqueName('link');
  const conversationId = await createConversation(page.request, name);
  try {
    await openChat(page, { name, id: conversationId });
    await openRowMenu(page, conversationId);
    await page.getByRole('menuitem', { name: 'Share by link' }).click();

    const dialog = page.getByTestId('share-link-dialog');
    await expect(dialog).toBeVisible({ timeout: 10_000 });
    await expect(page.getByTestId('share-link-empty'), 'a fresh conversation has no links').toBeVisible();

    await page.getByTestId('share-link-create').click();

    // The URL is shown exactly once — the server stores only a hash of the
    // token — so it is read off the screen here rather than from any listing,
    // which is the whole point of that design.
    //
    // OFF THE ADDRESS ITSELF, not off the box around it. The box also holds
    // the "shown once" sentence, and adjacent text nodes concatenate with no
    // separator: reading the box yielded `…/shared/chat/<token>Copied`, a
    // token with the next sentence's first word on its end, which the reader
    // below then opened and was told the link did not exist. The whole
    // address is asserted rather than matched loosely, so a box that ever
    // welds prose onto the link again fails here rather than in the recipient
    // half thirty seconds later.
    const created = page.getByTestId('share-link-created-url');
    await expect(created).toBeVisible({ timeout: 15_000 });
    const shareUrl = ((await created.textContent()) ?? '').trim();
    expect(shareUrl, 'the dialog must show the one-shot link it just created, and nothing else').toMatch(
      /^https?:\/\/[^\s/]+\/(?:app\/)?shared\/chat\/[A-Za-z0-9_-]+$/,
    );

    const links = await readShareLinks(page, conversationId);
    expect(links, 'the server must hold exactly the one link the dialog created').toHaveLength(1);
    const linkId = links[0]?.id ?? '';
    expect(links[0]?.active).toBe(true);

    // THE RECIPIENT. A context of its own, with no storage state: this is the
    // half nothing proved, and the half a link that 404s only ever fails in.
    const reader = await browser.newContext({ storageState: { cookies: [], origins: [] } });
    try {
      const readerPage = await reader.newPage();
      await readerPage.goto(shareUrl);
      await expect(
        readerPage.getByTestId('shared-conversation'),
        'a link holder with no session must be able to read the conversation',
      ).toBeVisible({ timeout: 20_000 });
      await expect(readerPage.getByText(name)).toBeVisible({ timeout: 10_000 });
      // Seeded through the API and never spoken in, so the transcript is
      // empty — the page must say so rather than render nothing at all.
      await expect(readerPage.getByTestId('shared-conversation-empty')).toBeVisible();

      // The server counted the visit. This is the owner-facing evidence that
      // the anonymous read really reached the store, independent of what the
      // reader's page rendered.
      await expect
        .poll(async () => (await readShareLinks(page, conversationId))[0]?.access_count ?? 0, {
          timeout: 20_000,
          message: 'the link must record the anonymous read',
        })
        .toBeGreaterThan(0);

      // REVOKE, from the same dialog the owner still has open.
      await page.getByTestId('share-link-revoke').click();
      // #3747: revoking asks first.
      await page.getByTestId('share-link-revoke-confirm').getByRole('button', { name: 'Revoke' }).click();
      await expect
        .poll(async () => (await readShareLinks(page, conversationId)).find((link) => link.id === linkId)?.active ?? true, {
          timeout: 20_000,
          message: 'the revoked link must be inactive on the server',
        })
        .toBe(false);

      // …and the recipient's page stops working, which is the only statement
      // that matters to the person who revoked it.
      await readerPage.reload();
      await expect(
        readerPage.getByTestId('shared-conversation-unavailable'),
        'a revoked link must stop opening the conversation',
      ).toBeVisible({ timeout: 20_000 });
    } finally {
      await reader.close();
    }
  } finally {
    await removeConversation(page.request, conversationId);
  }
});

// ─────────────────────────────────────────────────────────────────────────────
// legacy use case: pin a conversation to the top of the sidebar list, and unpin it
// ─────────────────────────────────────────────────────────────────────────────
test('S3: pin moves the conversation into the sidebar\'s pinned group on the server, and unpin takes it out', async ({ page }) => {
  // The same arithmetic S1 states: a chat page load and two 20 s server polls
  // do not fit in the 30 s default.
  test.setTimeout(120_000);
  const name = uniqueName('pin');
  const conversationId = await createConversation(page.request, name);
  try {
    expect(await readPinnedIds(page)).not.toContain(conversationId);

    await openChat(page, { name, id: conversationId });
    await openRowMenu(page, conversationId);
    await page.getByRole('menuitem', { name: 'Pin', exact: true }).click();

    // The list moves the row optimistically whatever happens, so the listing
    // the NEXT reader gets is the only honest measurement.
    await expect
      .poll(async () => readPinnedIds(page), {
        timeout: 20_000,
        message: 'a pinned conversation must be in the pinned group the sidebar listing builds',
      })
      .toContain(conversationId);

    await openRowMenu(page, conversationId);
    await page.getByRole('menuitem', { name: 'Unpin' }).click();
    await expect
      .poll(async () => readPinnedIds(page), {
        timeout: 20_000,
        message: 'an unpinned conversation must leave the pinned group',
      })
      .not.toContain(conversationId);
  } finally {
    await removeConversation(page.request, conversationId);
  }
});

// ─────────────────────────────────────────────────────────────────────────────
// legacy use case: export a conversation
//
// This test used to state the OPPOSITE: that the entry was rendered disabled
// with two options labelled `Option1`/`Option2` wired to nothing, because
// there was no route behind them at all. It was written to fail the day export
// was implemented rather than to pass silently. That day is this change (issue
// 851), so the assertion is now the real one.
//
// WHAT MAKES "IT EXPORTED" MEAN SOMETHING. Not that a menu item was clickable,
// and not that a download event fired — a browser will happily save an empty
// file. The RESPONSE is read: the export route answered 200, offered itself as
// an attachment, and the document it returned carries the name of the
// conversation the row belongs to. A stub that answered 200 with nothing would
// fail on the last of those three.
// ─────────────────────────────────────────────────────────────────────────────
test('S4: the row menu exports the conversation, in the format the entry names', async ({ page }) => {
  // As S1: measured running out of the 30 s default in the cleanup call, which
  // is a report about the clock rather than about the export entry.
  test.setTimeout(120_000);
  const name = uniqueName('export');
  const conversationId = await createConversation(page.request, name);
  try {
    await openChat(page, { name, id: conversationId });
    await openRowMenu(page, conversationId);

    const exportItem = page.getByRole('menuitem', { name: 'Export' });
    await expect(exportItem).toBeVisible({ timeout: 10_000 });
    await expect(exportItem, 'export is implemented; the entry must be reachable').not.toHaveAttribute(
      'aria-disabled',
      'true',
    );
    const response = await exportAs(page, conversationId, 'Markdown (.md)', 'md');
    expect(response.status(), `the export route must serve the document: ${response.statusText()}`).toBe(200);
    expect(
      response.headers()['content-disposition'] ?? '',
      'an export the browser renders instead of saving is not an export',
    ).toContain('attachment');
    expect(
      await response.text(),
      'the document must be THIS conversation, not an empty file that merely answered 200',
    ).toContain(name);
  } finally {
    await removeConversation(page.request, conversationId);
  }
});

// The second format the menu offers. Same route, same conversation, a document
// a program can read back rather than one a person reads.
test('S5: the JSON export carries the conversation as data', async ({ page }) => {
  test.setTimeout(120_000);
  const name = uniqueName('exportjson');
  const conversationId = await createConversation(page.request, name);
  try {
    await openChat(page, { name, id: conversationId });
    await openRowMenu(page, conversationId);
    const response = await exportAs(page, conversationId, 'JSON (.json)', 'json');
    expect(response.status(), `the JSON export must be served: ${response.statusText()}`).toBe(200);
    const document = (await response.json()) as { readonly name?: string; readonly messages?: readonly unknown[] };
    expect(document.name, 'the document must name the conversation it exported').toBe(name);
    expect(Array.isArray(document.messages), 'the document must carry a transcript, even an empty one').toBe(true);
  } finally {
    await removeConversation(page.request, conversationId);
  }
});
