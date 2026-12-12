/**
 * Issue 3559: the rail's Chats caption (Search, New folder, New chat, "⋯")
 * scrolled away with the chat list. It now sticks to the top of the rail's
 * scroll region.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { createConversation, deleteConversation, AUTOTEST_PREFIX } from '../../fixtures/api';

const conversations: string[] = [];

test.afterEach(async ({ request }) => {
  for (const id of conversations.splice(0)) await deleteConversation(request, id).catch(() => undefined);
});

test('the Chats caption and its search stay in view while the rail scrolls', async ({ page, request }) => {
  test.setTimeout(90_000);
  const stamp = String(Date.now()).slice(-7);
  for (let index = 0; index < 30; index += 1) {
    conversations.push(await createConversation(request, `${AUTOTEST_PREFIX}rail-${stamp}-${index}`));
  }
  await page.setViewportSize({ width: 1280, height: 600 });
  await page.goto(`${BASE_URL}/app/chat`, { waitUntil: 'domcontentloaded' });
  const search = page.getByTestId('shell-chats-search');
  await expect(search).toBeVisible({ timeout: 20_000 });

  // The rail's scroll region is the nearest scrolling ancestor of the caption.
  const scrolled = await page.getByTestId('shell-chats-caption-bar').evaluate((bar) => {
    let node = bar.parentElement;
    while (node !== null && getComputedStyle(node).overflowY !== 'auto') node = node.parentElement;
    if (node === null) return 0;
    // Part way, so the chat list is still under the caption.
    node.scrollTop = 300;
    return node.scrollTop;
  });
  expect(scrolled, 'the rail must have enough chats to scroll').toBeGreaterThan(0);
  await expect(search, 'the search stays in reach after the rail scrolled').toBeInViewport();
  await expect(page.getByTestId('shell-chats-new')).toBeInViewport();
});
