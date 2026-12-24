/**
 * The address of a chat in the browser: `/app/{project}/chat/{guid}` (issue 4458).
 *
 * A journey creates its chat through the API and knows it by its number. The
 * address names it by the GUID, so these helpers ask the server which chat the
 * address on screen is, in the project the address names.
 */
import { expect, type APIRequestContext, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { DEFAULT_PROJECT_ID } from './project';

const GUID = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}';
const CHAT_ADDRESS = new RegExp(`/app/(${GUID})/chat/(${GUID})$`);

/** One chat under both of its ids. Without a project, `chatPath` matches the chat in any project. */
export interface ChatIds {
  readonly number: string;
  readonly guid: string;
  readonly projectId?: string;
}

/** Reads both ids of a chat a journey knows by its number. */
export async function chatIds(request: APIRequestContext, conversationId: string | number, projectId: string = DEFAULT_PROJECT_ID): Promise<ChatIds> {
  const detail = await request.get(`${BASE_URL}/api/v2/elitea_core/conversation/prompt_lib/${projectId}/${String(conversationId)}`);
  expect(detail.status(), `chat ${String(conversationId)} must be readable in project ${projectId}`).toBe(200);
  const guid = String(((await detail.json()) as { uuid?: string }).uuid ?? '');
  expect(guid, `chat ${String(conversationId)} must carry its GUID`).toMatch(new RegExp(`^${GUID}$`));
  return { number: String(conversationId), guid, projectId };
}

/**
 * Matches a request URL for THIS chat: `/elitea_core/{resource}/prompt_lib/{project}/{chat}{tail}`.
 *
 * The page names a chat by its GUID or, in a few calls, by its number, so both
 * match. A request for another chat does not, and neither does a longer number
 * that starts with this one. Use it for every wait, mocked route and "was not
 * sent" check: a filter with the number alone never sees a GUID request, and a
 * "was not sent" check then passes without checking anything.
 */
export function chatPath(chat: ChatIds, resource: string, tail = ''): RegExp {
  return new RegExp(`/elitea_core/${resource}/prompt_lib/${chat.projectId ?? '[^/?#]+'}/(?:${chat.number}|${chat.guid})${tail}(?:[?#]|$)`);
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
    expect(conversationId).toMatch(/^[0-9a-f-]{36}$/);
  }).toPass({ timeout: options.timeout ?? 20_000 });
  return conversationId;
}

/** Waits until the address is the full address of this chat. */
export async function expectChatAddress(page: Page, conversationId: string | number, options: { readonly timeout?: number } = {}): Promise<void> {
  await expect(async () => {
    expect(await openChatNumber(page, { timeout: 5_000 }), `the address ${page.url()} must be that of chat ${String(conversationId)}`).toBe(String(conversationId));
  }).toPass({ timeout: options.timeout ?? 20_000 });
}
