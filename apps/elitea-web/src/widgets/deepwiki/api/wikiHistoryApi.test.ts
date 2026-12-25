/**
 * Reading a stored wiki chat back.
 *
 * MSW, NOT `vi.mock`, for the reason `wikiChatApi.test.ts` gives: intercepting
 * the request proves the URL, the query and the reading of what comes back,
 * where a mocked client would only prove a function was called.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { deleteWikiConversation, listWikiConversations, loadWikiTranscript } from './wikiHistoryApi';

const BASE = 'http://elitea.test/api/v2';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

function textGroup(content: string, extra: Record<string, unknown> = {}) {
  return {
    ...extra,
    message_items: [{ item_type: 'text_message', item_details: { content } }],
  };
}

describe('listWikiConversations', () => {
  it('asks for this toolkit’s own hidden deepwiki conversations', async () => {
    let seen: URLSearchParams | undefined;
    server.use(
      http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, ({ request }) => {
        seen = new URL(request.url).searchParams;
        return HttpResponse.json({ total: 0, rows: [] });
      }),
    );

    await listWikiConversations('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000');

    // Each of these five carries a distinct rule, and dropping any one of them
    // is silent: the list simply comes back with the wrong rows in it.
    expect(seen?.get('source')).toBe('deepwiki');
    expect(seen?.get('entity_name')).toBe('toolkit');
    expect(seen?.get('entity_meta_id')).toBe('00000042-0000-4000-8001-000000000000');
    // Without this the listing excludes every wiki chat, because they are
    // filed hidden so they do not surface in the ordinary chat list.
    expect(seen?.get('hidden')).toBe('only');
    // Without this one member reads another member's questions: the listing
    // has never read is_private.
    expect(seen?.get('mine')).toBe('true');
  });

  // `eliteaFetch` resolves the ENVELOPE. Reading `rows` off it yields
  // undefined on a 200 and renders as an empty history — issue #132's shape,
  // which has landed twice on this same endpoint family.
  it('reads the rows out of the envelope, not off it', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, () =>
        HttpResponse.json({
          total: 1,
          rows: [{ id: '00000011-0000-4000-8001-000000000000', name: 'earlier', meta: { wiki_chat_key: 'chat-1' } }],
        }),
      ),
    );

    const conversations = await listWikiConversations('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000');
    expect(conversations).toEqual([
      { id: '00000011-0000-4000-8001-000000000000', name: 'earlier', updatedAt: undefined, chatKey: 'chat-1' },
    ]);
  });

  it('reports a conversation with no key rather than inventing one', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/conversations/prompt_lib/:projectId`, () =>
        HttpResponse.json({ total: 1, rows: [{ id: '00000012-0000-4000-8001-000000000000', name: 'no key', meta: {} }] }),
      ),
    );

    const conversations = await listWikiConversations('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000');
    expect(conversations[0]?.chatKey).toBeUndefined();
  });
});

describe('loadWikiTranscript', () => {
  it('asks for the newest groups and shows them oldest first', async () => {
    let seen: URLSearchParams | undefined;
    server.use(
      http.get(
        `${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`,
        ({ request }) => {
          seen = new URL(request.url).searchParams;
          return HttpResponse.json({ message_groups: [] });
        },
      ),
    );

    await loadWikiTranscript('00000007-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000');

    // The NEWEST 200 (issue 3990, as Inventory Ask reads them): a long
    // conversation resumes at its latest turns. The reader reverses them, so
    // the transcript still reads top to bottom.
    expect(seen?.get('sort_order')).toBe('desc');
    expect(seen?.get('messages_limit')).toBe('200');
  });

  it('reads a question and its answer apart by the reply that pairs them', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, () =>
        HttpResponse.json({
          // Newest first, as the route answers `sort_order=desc`.
          message_groups: [
            textGroup('In wiki_pages/.', { reply_to_id: '00000001-0000-4000-8001-000000000000' }),
            textGroup('Where do the pages live?', { meta: { capability: 'research' } }),
          ],
        }),
      ),
    );

    expect(await loadWikiTranscript('00000007-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000')).toEqual([
      { role: 'user', content: 'Where do the pages live?', capability: 'research' },
      { role: 'assistant', content: 'In wiki_pages/.' },
    ]);
  });

  // Absence is not a claim. Reading a missing `is_error` as false is right;
  // reading a missing one as TRUE would paint every restored answer red, and
  // reading an unknown capability as a real one would mislabel the turn.
  it('marks a failed answer, and only a failed one', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, () =>
        HttpResponse.json({
          message_groups: [
            textGroup('a fine answer', { reply_to_id: '00000002-0000-4000-8001-000000000000' }),
            textGroup('the clone failed', { reply_to_id: '00000001-0000-4000-8001-000000000000', meta: { is_error: true } }),
            textGroup('q', { meta: { capability: 'telepathy' } }),
          ],
        }),
      ),
    );

    expect(await loadWikiTranscript('00000007-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000')).toEqual([
      { role: 'user', content: 'q' },
      { role: 'assistant', content: 'the clone failed', isError: true },
      { role: 'assistant', content: 'a fine answer' },
    ]);
  });

  // A group this drawer cannot render is DROPPED, not rendered as an empty
  // bubble: a wiki turn is one text item and nothing else.
  it('drops a group with nothing it can render', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, () =>
        HttpResponse.json({
          message_groups: [
            { message_items: [{ item_type: 'attachment_message', item_details: { name: 'x.png' } }] },
            { message_items: [] },
            {},
            textGroup('the one real turn'),
          ],
        }),
      ),
    );

    expect(await loadWikiTranscript('00000007-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000')).toEqual([
      { role: 'user', content: 'the one real turn' },
    ]);
  });

  it('reads an empty conversation as an empty transcript', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, () =>
        HttpResponse.json({}),
      ),
    );
    expect(await loadWikiTranscript('00000007-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000')).toEqual([]);
  });
});

describe('deleteWikiConversation', () => {
  // #873: the session list's delete action goes through the SAME route the
  // ordinary chat page's conversation list already calls — no new endpoint,
  // no new authorization rule.
  it('DELETEs the ordinary conversation route, by project and id', async () => {
    let seenMethod: string | undefined;
    let seenUrl: string | undefined;
    server.use(
      http.delete(
        `${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`,
        ({ request }) => {
          seenMethod = request.method;
          seenUrl = request.url;
          return new HttpResponse(null, { status: 204 });
        },
      ),
    );

    await deleteWikiConversation('00000007-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000');

    expect(seenMethod).toBe('DELETE');
    expect(seenUrl).toBe(`${BASE}/elitea_core/conversation/prompt_lib/00000007-0000-4000-8001-000000000000/00000011-0000-4000-8001-000000000000`);
  });

  it('throws on a refused delete rather than reporting success', async () => {
    server.use(
      http.delete(`${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`, () =>
        HttpResponse.json({ error: 'not found' }, { status: 404 }),
      ),
    );

    await expect(deleteWikiConversation('00000007-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000')).rejects.toThrow();
  });
});
