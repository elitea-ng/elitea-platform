/**
 * The Ask history reads (issue 3973), against rows that are NOT the tidy ones
 * the hook tests use: a listing row missing its key or name, message groups
 * without text, an answer without a question, and a delete the server refuses.
 * Every one of these is a shape the conversation routes can return.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { deleteAskConversation, listAskConversations, loadAskTranscript } from './askHistoryApi';

const BASE = 'http://elitea.test/api/v2';
const LIST_ROUTE = `${BASE}/elitea_core/conversations/prompt_lib/:projectId`;
const DETAIL_ROUTE = `${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`;

function text(content: unknown) {
  return { item_type: 'text_message', item_details: { content } };
}

function serveGroups(groups: readonly unknown[] | undefined): void {
  server.use(
    http.get(DETAIL_ROUTE, () =>
      HttpResponse.json(groups === undefined ? { id: '00000001-0000-4000-8001-000000000000' } : { id: '00000001-0000-4000-8001-000000000000', message_groups: groups }),
    ),
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('listAskConversations', () => {
  it('asks for this toolkit’s hidden Inventory conversations of the caller', async () => {
    const queries: URLSearchParams[] = [];
    server.use(
      http.get(LIST_ROUTE, ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ total: 0, rows: [] });
      }),
    );
    await expect(listAskConversations('7', '42')).resolves.toEqual([]);
    expect(Object.fromEntries(queries[0]!)).toEqual({
      source: 'inventory',
      entity_name: 'toolkit',
      entity_meta_id: '42',
      hidden: 'only',
      mine: 'true',
      limit: '20',
    });
  });

  it('lists a row without a key as not resumable, and fills what a row leaves out', async () => {
    server.use(
      http.get(LIST_ROUTE, () =>
        HttpResponse.json({
          total: 3,
          rows: [
            { id: '00000005-0000-4000-8001-000000000000', name: 'Who refunds?', updated_at: '2026-12-16T10:00:00Z', meta: { chat_key: 'key-a' } },
            { id: '00000006-0000-4000-8001-000000000000', name: 12, meta: { chat_key: 99 } },
            { name: null },
          ],
        }),
      ),
    );
    await expect(listAskConversations('7', '42')).resolves.toEqual([
      { id: '00000005-0000-4000-8001-000000000000', name: 'Who refunds?', updatedAt: '2026-12-16T10:00:00Z', chatKey: 'key-a', resumable: true },
      { id: '00000006-0000-4000-8001-000000000000', name: '', updatedAt: undefined, chatKey: undefined, resumable: false },
      { id: '', name: '', updatedAt: undefined, chatKey: undefined, resumable: false },
    ]);
  });
});

describe('loadAskTranscript', () => {
  it('reads the newest groups, oldest first', async () => {
    const queries: URLSearchParams[] = [];
    server.use(
      http.get(DETAIL_ROUTE, ({ request }) => {
        queries.push(new URL(request.url).searchParams);
        return HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', message_groups: [] });
      }),
    );
    await expect(loadAskTranscript('7', '100')).resolves.toEqual([]);
    expect(queries[0]?.get('sort_order')).toBe('desc');
    expect(queries[0]?.get('messages_limit')).toBe('200');
  });

  it('answers no turns for a conversation without message groups', async () => {
    serveGroups(undefined);
    await expect(loadAskTranscript('7', '100')).resolves.toEqual([]);
  });

  it('keeps a question whose answer never came, with an empty answer', async () => {
    serveGroups([{ id: '00000001-0000-4000-8001-000000000000', message_items: [text('Who refunds?')] }]);
    await expect(loadAskTranscript('7', '100')).resolves.toEqual([
      { question: 'Who refunds?', answer: '', citations: [] },
    ]);
  });

  it('reads the text item of a group, and an empty text when it has none', async () => {
    // Newest first, as the route answers.
    serveGroups([
      { id: '00000004-0000-4000-8001-000000000000', reply_to_id: '00000003-0000-4000-8001-000000000000', message_items: [text(42)] },
      { id: '00000003-0000-4000-8001-000000000000' },
      { id: '00000002-0000-4000-8001-000000000000', reply_to_id: '00000001-0000-4000-8001-000000000000', message_items: [{ item_type: 'attachment' }, text('The refund service.')] },
      { id: '00000001-0000-4000-8001-000000000000', message_items: [{ item_type: 'text_message' }, text('Who refunds?')] },
    ]);
    await expect(loadAskTranscript('7', '100')).resolves.toEqual([
      { question: 'Who refunds?', answer: 'The refund service.', citations: [] },
      { question: '', answer: '', citations: [] },
    ]);
  });

  it('keeps the first answer to a question and drops a second one', async () => {
    serveGroups([
      { id: '00000003-0000-4000-8001-000000000000', reply_to_id: '00000001-0000-4000-8001-000000000000', message_items: [text('A retry.')] },
      { id: '00000002-0000-4000-8001-000000000000', reply_to_id: '00000001-0000-4000-8001-000000000000', message_items: [text('The refund service.')] },
      { id: '00000001-0000-4000-8001-000000000000', message_items: [text('Who refunds?')] },
    ]);
    const turns = await loadAskTranscript('7', '100');
    expect(turns).toEqual([{ question: 'Who refunds?', answer: 'The refund service.', citations: [] }]);
  });

  it('maps stored citations onto the chips a live answer shows, and ignores a result that is not a document', async () => {
    serveGroups([
      { id: '00000004-0000-4000-8001-000000000000', reply_to_id: '00000003-0000-4000-8001-000000000000', meta: { result: 'not a document' }, message_items: [text('Second.')] },
      { id: '00000003-0000-4000-8001-000000000000', message_items: [text('And approvals?')] },
      {
        id: '00000002-0000-4000-8001-000000000000',
        reply_to_id: '00000001-0000-4000-8001-000000000000',
        meta: {
          result: {
            citations: [
              { entity_name: 'RefundService' },
              { source_toolkit: 'code', file_path: null },
              { source_toolkit: 'code', file_path: 'src/refunds/service.py' },
              'not a citation',
            ],
          },
        },
        message_items: [text('First.')],
      },
      { id: '00000001-0000-4000-8001-000000000000', message_items: [text('Who refunds?')] },
    ]);
    await expect(loadAskTranscript('7', '100')).resolves.toEqual([
      {
        question: 'Who refunds?',
        answer: 'First.',
        citations: [
          { kind: 'entity', name: 'RefundService' },
          { kind: 'file', source: 'code', path: 'src/refunds/service.py' },
        ],
      },
      { question: 'And approvals?', answer: 'Second.', citations: [] },
    ]);
  });

  it('marks a turn failed only when the server stored it so', async () => {
    serveGroups([
      { id: '00000004-0000-4000-8001-000000000000', reply_to_id: '00000003-0000-4000-8001-000000000000', meta: { is_error: 'yes' }, message_items: [text('Not a failure.')] },
      { id: '00000003-0000-4000-8001-000000000000', message_items: [text('And approvals?')] },
      { id: '00000002-0000-4000-8001-000000000000', reply_to_id: '00000001-0000-4000-8001-000000000000', meta: { is_error: true }, message_items: [text('The model refused.')] },
      { id: '00000001-0000-4000-8001-000000000000', message_items: [text('Who refunds?')] },
    ]);
    const turns = await loadAskTranscript('7', '100');
    expect(turns[0]).toEqual({ question: 'Who refunds?', answer: 'The model refused.', citations: [], failed: true });
    expect(turns[1]).not.toHaveProperty('failed');
  });
});

describe('deleteAskConversation', () => {
  it('deletes through the ordinary conversation delete', async () => {
    const deleted: string[] = [];
    server.use(
      http.delete(DETAIL_ROUTE, ({ params }) => {
        deleted.push(`${String(params['projectId'])}/${String(params['conversationId'])}`);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    await deleteAskConversation('7', '100');
    expect(deleted).toEqual(['7/100']);
  });

  it('rejects when the server refuses the delete', async () => {
    server.use(http.delete(DETAIL_ROUTE, () => HttpResponse.json({ error: 'not yours' }, { status: 403 })));
    await expect(deleteAskConversation('7', '100')).rejects.toThrow();
  });
});
