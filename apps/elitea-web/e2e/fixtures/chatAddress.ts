/**
 * The address of a chat in the browser: `/app/{project}/chat/{guid}` (issue 4458).
 *
 * These helpers ask the server which chat the address on screen is, in the
 * project the address names.
 */
import { expect, type APIRequestContext, type Page } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { DEFAULT_PROJECT_ID } from './project';

const GUID = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}';
const CHAT_ADDRESS = new RegExp(`/app/(${GUID})/chat/(${GUID})$`);

/** One chat. Without a project, `chatPath` matches the chat in any project. */
export interface ChatIds {
  readonly guid: string;
  readonly projectId?: string;
}

/** Reads a chat's own GUID back from the server. */
export async function chatIds(request: APIRequestContext, conversationId: string, projectId: string = DEFAULT_PROJECT_ID): Promise<ChatIds> {
  const detail = await request.get(`${BASE_URL}/api/v2/elitea_core/conversation/prompt_lib/${projectId}/${conversationId}`);
  expect(detail.status(), `chat ${conversationId} must be readable in project ${projectId}`).toBe(200);
  const guid = String(((await detail.json()) as { uuid?: string }).uuid ?? '');
  expect(guid, `chat ${conversationId} must carry its GUID`).toMatch(new RegExp(`^${GUID}$`));
  return { guid, projectId };
}

/**
 * Matches a request URL for THIS chat: `/elitea_core/{resource}/prompt_lib/{project}/{chat}{tail}`.
 *
 * Use it for every wait, mocked route and "was not sent" check.
 */
export function chatPath(chat: ChatIds, resource: string, tail = ''): RegExp {
  return new RegExp(`/elitea_core/${resource}/prompt_lib/${chat.projectId ?? '[^/?#]+'}/${chat.guid}${tail}(?:[?#]|$)`);
}

/** Waits until the address is a chat's full address, and returns that chat's id. */
export async function openChatId(page: Page, options: { readonly timeout?: number } = {}): Promise<string> {
  let conversationId = '';
  await expect(async () => {
    const address = CHAT_ADDRESS.exec(new URL(page.url()).pathname);
    expect(address, `the address ${page.url()} must name a project and a chat by its GUID`).not.toBeNull();
    const detail = await page.request.get(`${BASE_URL}/api/v2/elitea_core/conversation/prompt_lib/${address?.[1] ?? ''}/${address?.[2] ?? ''}`);
    expect(detail.status(), 'the chat in the address must be readable').toBe(200);
    conversationId = String(((await detail.json()) as { id?: string }).id ?? '');
    expect(conversationId).toMatch(/^[0-9a-f-]{36}$/);
  }).toPass({ timeout: options.timeout ?? 20_000 });
  return conversationId;
}

/** Waits until the address is the full address of this chat. */
export async function expectChatAddress(page: Page, conversationId: string, options: { readonly timeout?: number } = {}): Promise<void> {
  await expect(async () => {
    expect(await openChatId(page, { timeout: 5_000 }), `the address ${page.url()} must be that of chat ${conversationId}`).toBe(conversationId);
  }).toPass({ timeout: options.timeout ?? 20_000 });
}
