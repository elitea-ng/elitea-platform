/**
 * The address of a chat in the browser: `/app/{project}/chat/{guid}` (issue 4458).
 *
 * A journey creates its chat through the API and knows it by its number. The
 * address names it by the GUID, so these helpers ask the server which chat the
 * address on screen is, in the project the address names.
 */
import { expect, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';

const GUID = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}';
const CHAT_ADDRESS = new RegExp(`/app/(\\d+)/chat/(${GUID})$`);

/** For a mocked route: the chat by its number or by a GUID, as a regular expression source. */
export function chatRef(conversationId: string | number): string {
  return `(?:${String(conversationId)}|${GUID})`;
}

/** Waits until the address is a chat's full address, and returns that chat's number. */
export async function openChatNumber(page: Page, options: { readonly timeout?: number } = {}): Promise<string> {
  let conversationId = '';
  await expect(async () => {
    const address = CHAT_ADDRESS.exec(new URL(page.url()).pathname);
    expect(address, `the address ${page.url()} must name a project and a chat by its GUID`).not.toBeNull();
    const detail = await page.request.get(`${BASE_URL}/api/v2/elitea_core/conversation/prompt_lib/${address?.[1] ?? ''}/${address?.[2] ?? ''}`);
    expect(detail.status(), 'the chat in the address must be readable').toBe(200);
    conversationId = String(((await detail.json()) as { id?: number | string }).id ?? '');
    expect(conversationId).toMatch(/^\d+$/);
  }).toPass({ timeout: options.timeout ?? 20_000 });
  return conversationId;
}

/** Waits until the address is the full address of this chat. */
export async function expectChatAddress(page: Page, conversationId: string | number, options: { readonly timeout?: number } = {}): Promise<void> {
  await expect(async () => {
    expect(await openChatNumber(page, { timeout: 5_000 }), `the address ${page.url()} must be that of chat ${String(conversationId)}`).toBe(String(conversationId));
  }).toPass({ timeout: options.timeout ?? 20_000 });
}
