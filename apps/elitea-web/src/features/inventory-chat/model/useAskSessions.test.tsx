/**
 * The Ask panel's saved conversations (issue 3973): listed through the
 * ordinary conversation listing with the Inventory source, resumed by adopting
 * the stored key and turns, deleted through the ordinary delete.
 *
 * The conversation routes are served by the v2.yaml-generated MSW handlers,
 * with only the rows that matter overridden.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, waitFor } from '@testing-library/react';

import type { InventoryTarget } from '@/entities/inventory';
import {
  getDeleteConversationMockHandler,
  getGetConversationMockHandler,
  getGetConversationResponseMock,
  getListConversationsMockHandler,
  getListConversationsResponseMock,
} from '@/shared/api/generated/chat/chat.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../__tests__/testUtils';
import { useAskSessions } from './useAskSessions';
import { useInventoryAsk } from './useInventoryAsk';

const BASE = 'http://elitea.test/api/v2';
const TARGET: InventoryTarget = { projectId: '7', toolkitId: '42', settings: { bucket: 'graphs' } };

const STORED_ROW = getListConversationsResponseMock().rows[0];

function serveList(chatKeys: readonly string[]): URLSearchParams[] {
  const queries: URLSearchParams[] = [];
  server.use(
    getListConversationsMockHandler(({ request }) => {
      queries.push(new URL(request.url).searchParams);
      return {
        total: chatKeys.length,
        rows: chatKeys.map((chatKey, index) => ({
          ...STORED_ROW!,
          id: 100 + index,
          name: `Question ${String(index)}`,
          meta: { is_hidden: true, chat_key: chatKey },
        })),
      };
    }),
  );
  return queries;
}

function serveTranscript(): void {
  server.use(
    getGetConversationMockHandler({
      ...getGetConversationResponseMock(),
      // NEWEST FIRST, as the route answers without `sort_order=asc`; the oldest
      // answer's question fell outside the page and must be dropped.
      message_groups: [
        {
          id: 4,
          reply_to_id: 3,
          meta: { source: 'inventory', is_error: true },
          message_items: [{ item_type: 'text_message', item_details: { content: 'The model refused.' } }],
        },
        { id: 3, message_items: [{ item_type: 'text_message', item_details: { content: 'And approvals?' } }] },
        {
          id: 2,
          reply_to_id: 1,
          meta: { source: 'inventory', result: {
              // The engine's shape, as the facade stored it: an entity by name,
              // a file, and a repeat the parser drops.
              citations: [
                { entity_name: 'RefundService' },
                { source_toolkit: 'code', file_path: 'src/refunds/service.py' },
                { entity_name: 'RefundService' },
              ],
              tokens_in: 12,
            } },
          message_items: [{ item_type: 'text_message', item_details: { content: 'The refund service.' } }],
        },
        { id: 1, message_items: [{ item_type: 'text_message', item_details: { content: 'Who refunds?' } }] },
        {
          id: 0,
          reply_to_id: -1,
          message_items: [{ item_type: 'text_message', item_details: { content: 'orphan answer' } }],
        },
      ],
    }),
  );
}

function render() {
  return renderHookWithProviders(() => {
    const ask = useInventoryAsk(TARGET);
    return { ask, sessions: useAskSessions(TARGET, ask, { enabled: true }) };
  });
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('useAskSessions', () => {
  it("lists this toolkit's own hidden Inventory conversations", async () => {
    const queries = serveList(['key-a', 'key-b']);
    const { result } = render();

    await waitFor(() => {
      expect(result.current.sessions.conversations).toHaveLength(2);
    });
    const query = queries[0]!;
    expect(query.get('source')).toBe('inventory');
    expect(query.get('entity_name')).toBe('toolkit');
    expect(query.get('entity_meta_id')).toBe('42');
    expect(query.get('hidden')).toBe('only');
    expect(query.get('mine')).toBe('true');
    expect(result.current.sessions.conversations[0]).toMatchObject({ chatKey: 'key-a', resumable: true });
    // A fresh panel is a NEW conversation: nothing listed is current.
    expect(result.current.sessions.currentId).toBeUndefined();
  });

  it('resumes a session: its turns, its citations, and its key on the next question', async () => {
    serveList(['key-a']);
    serveTranscript();
    const headers: Headers[] = [];
    server.use(
      http.post(`${BASE}/inventory/tools/:projectId/:family/:tool/invoke`, ({ request }) => {
        headers.push(request.headers);
        return HttpResponse.json({ invocation_id: 'inv-1', status: 'Started' });
      }),
      http.get(`${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`, () =>
        HttpResponse.json({ status: 'InProgress' }),
      ),
    );
    const { result } = render();
    await waitFor(() => {
      expect(result.current.sessions.conversations).toHaveLength(1);
    });

    act(() => {
      result.current.sessions.resume(result.current.sessions.conversations[0]!);
    });
    await waitFor(() => {
      expect(result.current.ask.turns).toHaveLength(2);
    });
    expect(result.current.ask.turns).toEqual([
      {
        question: 'Who refunds?',
        answer: 'The refund service.',
        citations: [
          { kind: 'entity', name: 'RefundService' },
          { kind: 'file', source: 'code', path: 'src/refunds/service.py' },
        ],
      },
      { question: 'And approvals?', answer: 'The model refused.', citations: [], failed: true },
    ]);
    expect(result.current.ask.chatKey).toBe('key-a');
    expect(result.current.sessions.currentId).toBe('100');

    act(() => {
      result.current.ask.ask('And who approves them?');
    });
    await waitFor(() => {
      expect(headers).toHaveLength(1);
    });
    expect(headers[0]!.get('X-Elitea-Inventory-Chat')).toBe('key-a');
    expect(headers[0]!.get('X-Elitea-Inventory-Toolkit')).toBe('42');
  });

  it('deletes through the ordinary conversation delete, and starts afresh when it was the open one', async () => {
    serveList(['key-a']);
    serveTranscript();
    const deleted: string[] = [];
    server.use(
      getDeleteConversationMockHandler(({ params }) => {
        deleted.push(String(params['conversationId']));
      }),
    );
    const { result } = render();
    await waitFor(() => {
      expect(result.current.sessions.conversations).toHaveLength(1);
    });
    act(() => {
      result.current.sessions.resume(result.current.sessions.conversations[0]!);
    });
    await waitFor(() => {
      expect(result.current.ask.chatKey).toBe('key-a');
    });

    act(() => {
      result.current.sessions.remove(result.current.sessions.conversations[0]!);
    });
    await waitFor(() => {
      expect(deleted).toEqual(['100']);
    });
    await waitFor(() => {
      expect(result.current.ask.chatKey).not.toBe('key-a');
    });
    expect(result.current.ask.turns).toEqual([]);
  });
});
