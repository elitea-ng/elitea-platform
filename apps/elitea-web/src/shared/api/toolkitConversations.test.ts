/**
 * The one reader of a toolkit's saved chats (issue 3990), shared by the
 * DeepWiki chat and the Inventory Ask panel: the listing's filters, the chat
 * key read from the slice's own `meta` field, and the newest groups returned
 * oldest first.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { server } from '@/test/setup';

import { configureGeneratedClient, resetGeneratedClient } from './generated/mutator';
import { deleteToolkitConversation, listToolkitConversations, loadStoredGroups } from './toolkitConversations';

const BASE = 'http://elitea.test/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('listToolkitConversations', () => {
  it("asks for the caller's hidden conversations of this toolkit and source, and reads the key from the slice's field", async () => {
    let query: URLSearchParams | undefined;
    server.use(
      http.get(`${BASE}/elitea_core/conversations/prompt_lib/7`, ({ request }) => {
        query = new URL(request.url).searchParams;
        return HttpResponse.json({
          total: 2,
          rows: [
            { id: 5, name: 'Routing', updated_at: '2026-12-17T10:00:00Z', meta: { chat_key: 'k-5', wiki_chat_key: 'other' } },
            { id: 4, name: 7, meta: {} },
          ],
        });
      }),
    );
    const rows = await listToolkitConversations({ projectId: 7, toolkitId: 42, source: 'inventory', keyField: 'chat_key' });
    expect(Object.fromEntries(query ?? [])).toMatchObject({
      source: 'inventory',
      entity_name: 'toolkit',
      entity_meta_id: '42',
      hidden: 'only',
      mine: 'true',
    });
    expect(rows).toEqual([
      { id: '5', name: 'Routing', updatedAt: '2026-12-17T10:00:00Z', chatKey: 'k-5' },
      { id: '4', name: '', updatedAt: undefined, chatKey: undefined },
    ]);
  });
});

describe('loadStoredGroups', () => {
  it('reads the newest groups and returns them oldest first', async () => {
    let query: URLSearchParams | undefined;
    server.use(
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/7/5`, ({ request }) => {
        query = new URL(request.url).searchParams;
        return HttpResponse.json({
          message_groups: [
            { reply_to_id: 1, meta: { capability: 'ask' }, message_items: [{ item_type: 'text_message', item_details: { content: 'answer' } }] },
            { message_items: [{ item_type: 'attachment' }, { item_type: 'text_message', item_details: { content: 'question' } }] },
          ],
        });
      }),
    );
    const groups = await loadStoredGroups(7, '5');
    expect(query?.get('sort_order')).toBe('desc');
    expect(query?.get('messages_limit')).toBe('200');
    expect(groups).toEqual([
      { isAnswer: false, text: 'question', meta: {} },
      { isAnswer: true, text: 'answer', meta: { capability: 'ask' } },
    ]);
  });
});

describe('deleteToolkitConversation', () => {
  it('uses the ordinary conversation delete', async () => {
    let deleted = false;
    server.use(
      http.delete(`${BASE}/elitea_core/conversation/prompt_lib/7/5`, () => {
        deleted = true;
        return new HttpResponse(null, { status: 204 });
      }),
    );
    await deleteToolkitConversation(7, '5');
    expect(deleted).toBe(true);
  });
});
