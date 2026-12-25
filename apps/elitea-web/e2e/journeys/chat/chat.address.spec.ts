/**
 * The address of a chat (issue 4458): `/app/{project}/chat/{guid}`.
 *
 * It names the project and the chat, so a copied address opens the same chat
 * for everybody who may read it. An address with the chat's number is an older
 * form: it opens the chat too, and the full form takes its place.
 *
 * The unit suite covers every place that builds an address and the project
 * switch (`src/routes/__tests__/chatAddress.test.tsx`). These journeys prove
 * the same on the real server and with a real reload.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';
import { AUTOTEST_PREFIX, createConversation, deleteConversation } from '../../fixtures/api';
import { expectChatAddress } from '../../fixtures/chatAddress';
import { DEFAULT_PROJECT_ID } from '../../fixtures/project';

test('an address with the number opens the chat, becomes the full address, and keeps its query', async ({ page }) => {
  const conversationId = await createConversation(page.request, `${AUTOTEST_PREFIX}address-${Date.now()}`);
  try {
    await page.goto(`${BASE_URL}/app/chat`, { waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 20_000 });
    await page.goto(`${BASE_URL}/app/chat/${conversationId}?message_id=none#end`, { waitUntil: 'domcontentloaded' });
    await expectChatAddress(page, conversationId);
    const address = new URL(page.url());
    expect(address.searchParams.get('message_id')).toBe('none');
    expect(address.hash).toBe('#end');

    // The full address opens the chat by itself, after a reload too.
    await page.reload({ waitUntil: 'domcontentloaded' });
    await expect(page.getByTestId('chat-message-input')).toBeEditable({ timeout: 20_000 });
    expect(page.url()).toBe(address.href);

    // The number left no history entry of its own.
    await page.goBack({ waitUntil: 'domcontentloaded' });
    await expect(page).toHaveURL(/\/app\/chat$/, { timeout: 15_000 });
  } finally {
    await deleteConversation(page.request, conversationId);
  }
});

test('an address of a project the person is not in says so, and one that names no chat is not found', async ({ page }) => {
  await page.goto(`${BASE_URL}/app/3f2a0000-0000-4000-8000-0000000000ff/chat/3f2a0000-0000-4000-8000-000000000001`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('chat-address-no-project')).toBeVisible({ timeout: 20_000 });

  await page.goto(`${BASE_URL}/app/${DEFAULT_PROJECT_ID}/chat/3f2a0000-0000-4000-8000-000000000001`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('chat-address-no-chat')).toBeVisible({ timeout: 20_000 });
});
