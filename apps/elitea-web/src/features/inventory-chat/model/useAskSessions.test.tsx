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
const TARGET: InventoryTarget = { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings: { bucket: 'graphs' } };

const STORED_ROW = getListConversationsResponseMock().rows[0];
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;
const LIST_ROUTE = `${BASE}/elitea_core/conversations/prompt_lib/:projectId`;
const DETAIL_ROUTE = `${BASE}/elitea_core/conversation/prompt_lib/:projectId/:conversationId`;

/** A finished `investigate` poll, in the engine's envelope. */
function answeredPoll(answer: string) {
  const document = JSON.stringify({ answer, citations: [] });
  return {
    status: 'Completed',
    result: JSON.stringify([{ object_type: 'message', result_target: 'response', data: document }]),
  };
}

/** Resume the first listed session and wait until its key is the panel's. */
async function resumeFirst(result: { current: ReturnType<typeof useSessionsHarness> }, key: string) {
  await waitFor(() => {
    expect(result.current.sessions.conversations.length).toBeGreaterThan(0);
  });
  act(() => {
    result.current.sessions.resume(result.current.sessions.conversations[0]!);
  });
  await waitFor(() => {
    expect(result.current.ask.chatKey).toBe(key);
  });
}

function serveList(chatKeys: readonly string[]): URLSearchParams[] {
  const queries: URLSearchParams[] = [];
  server.use(
    getListConversationsMockHandler(({ request }) => {
      queries.push(new URL(request.url).searchParams);
      return {
        total: chatKeys.length,
        rows: chatKeys.map((chatKey, index) => ({
          ...STORED_ROW!,
          id: `${String(100 + index).padStart(8, '0')}-0000-4000-8001-000000000000`,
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
          id: '00000004-0000-4000-8001-000000000000',
          reply_to_id: '00000003-0000-4000-8001-000000000000',
          meta: { source: 'inventory', is_error: true },
          message_items: [{ item_type: 'text_message', item_details: { content: 'The model refused.' } }],
        },
        { id: '00000003-0000-4000-8001-000000000000', message_items: [{ item_type: 'text_message', item_details: { content: 'And approvals?' } }] },
        {
          id: '00000002-0000-4000-8001-000000000000',
          reply_to_id: '00000001-0000-4000-8001-000000000000',
          meta: {
            source: 'inventory',
            result: {
              // The engine's shape, as the facade stored it: an entity by name,
              // a file, and a repeat the parser drops.
              citations: [
                { entity_name: 'RefundService' },
                { source_toolkit: 'code', file_path: 'src/refunds/service.py' },
                { entity_name: 'RefundService' },
              ],
              tokens_in: 12,
            },
          },
          message_items: [{ item_type: 'text_message', item_details: { content: 'The refund service.' } }],
        },
        { id: '00000001-0000-4000-8001-000000000000', message_items: [{ item_type: 'text_message', item_details: { content: 'Who refunds?' } }] },
        {
          id: 0,
          reply_to_id: -1,
          message_items: [{ item_type: 'text_message', item_details: { content: 'orphan answer' } }],
        },
      ],
    }),
  );
}

function useSessionsHarness() {
  const ask = useInventoryAsk(TARGET);
  return { ask, sessions: useAskSessions(TARGET, ask, { enabled: true }) };
}

function render() {
  return renderHookWithProviders(useSessionsHarness);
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
    expect(query.get('entity_meta_id')).toBe('00000042-0000-4000-8001-000000000000');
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
    expect(result.current.sessions.currentId).toBe('00000100-0000-4000-8001-000000000000');

    act(() => {
      result.current.ask.ask('And who approves them?');
    });
    await waitFor(() => {
      expect(headers).toHaveLength(1);
    });
    expect(headers[0]!.get('X-Elitea-Inventory-Chat')).toBe('key-a');
    expect(headers[0]!.get('X-Elitea-Inventory-Toolkit')).toBe('00000042-0000-4000-8001-000000000000');

    // Busy while it runs, so the menu refuses a switch; then let it settle.
    await waitFor(() => {
      expect(result.current.sessions.busy).toBe(true);
    });
    server.use(http.get(INVOCATION_ROUTE, () => HttpResponse.json(answeredPoll('Finance approves.'))));
    await waitFor(() => {
      expect(result.current.sessions.busy).toBe(false);
    });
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
      expect(deleted).toEqual(['00000100-0000-4000-8001-000000000000']);
    });
    await waitFor(() => {
      expect(result.current.ask.chatKey).not.toBe('key-a');
    });
    expect(result.current.ask.turns).toEqual([]);
  });
  it('refreshes the list when a question settles, so the new conversation shows', async () => {
    const queries = serveList([]);
    server.use(
      http.post(INVOKE_ROUTE, () => HttpResponse.json({ invocation_id: 'inv-1', status: 'Started' })),
      http.get(INVOCATION_ROUTE, () => HttpResponse.json(answeredPoll('The refund service.'))),
    );
    const { result } = render();
    await waitFor(() => {
      expect(queries).toHaveLength(1);
    });
    act(() => {
      result.current.ask.ask('Who refunds?');
    });
    await waitFor(() => {
      expect(result.current.ask.turns).toHaveLength(1);
    });
    await waitFor(() => {
      expect(queries).toHaveLength(2);
    });
  });

  it('lists nothing when the listing fails, rather than a stale or broken list', async () => {
    let calls = 0;
    server.use(
      http.get(LIST_ROUTE, () => {
        calls += 1;
        return HttpResponse.json({ error: 'unavailable' }, { status: 503 });
      }),
    );
    const { result } = render();
    await waitFor(() => {
      expect(calls).toBe(1);
    });
    expect(result.current.sessions.conversations).toEqual([]);
    expect(result.current.sessions.currentId).toBeUndefined();
  });

  it('does not adopt a stored conversation that has no key to continue it under', async () => {
    server.use(
      http.get(LIST_ROUTE, () => HttpResponse.json({ total: 1, rows: [{ ...STORED_ROW!, id: '00000100-0000-4000-8001-000000000000', meta: {} }] })),
    );
    serveTranscript();
    const { result } = render();
    await waitFor(() => {
      expect(result.current.sessions.conversations).toHaveLength(1);
    });
    const key = result.current.ask.chatKey;
    act(() => {
      result.current.sessions.resume(result.current.sessions.conversations[0]!);
    });
    await waitFor(() => {
      expect(result.current.sessions.busy).toBe(false);
    });
    expect(result.current.ask.chatKey).toBe(key);
    expect(result.current.ask.turns).toEqual([]);
  });

  it('keeps the open conversation when a session that failed to load is picked', async () => {
    serveList(['key-a']);
    server.use(http.get(DETAIL_ROUTE, () => HttpResponse.json({ error: 'gone' }, { status: 404 })));
    const { result } = render();
    await waitFor(() => {
      expect(result.current.sessions.conversations).toHaveLength(1);
    });
    const key = result.current.ask.chatKey;
    act(() => {
      result.current.sessions.resume(result.current.sessions.conversations[0]!);
    });
    await waitFor(() => {
      expect(result.current.sessions.busy).toBe(false);
    });
    expect(result.current.ask.chatKey).toBe(key);
  });

  it('keeps the open conversation when another one is deleted', async () => {
    serveList(['key-a', 'key-b']);
    serveTranscript();
    const deleted: string[] = [];
    server.use(
      getDeleteConversationMockHandler(({ params }) => {
        deleted.push(String(params['conversationId']));
      }),
    );
    const { result } = render();
    await resumeFirst(result, 'key-a');
    const turns = result.current.ask.turns;

    act(() => {
      result.current.sessions.remove(result.current.sessions.conversations[1]!);
    });
    await waitFor(() => {
      expect(deleted).toEqual(['00000101-0000-4000-8001-000000000000']);
    });
    expect(result.current.ask.chatKey).toBe('key-a');
    expect(result.current.ask.turns).toBe(turns);
  });

  it('keeps the conversation on screen when the server refuses its delete', async () => {
    serveList(['key-a']);
    serveTranscript();
    let attempts = 0;
    server.use(
      http.delete(DETAIL_ROUTE, () => {
        attempts += 1;
        return HttpResponse.json({ error: 'not yours' }, { status: 403 });
      }),
    );
    const { result } = render();
    await resumeFirst(result, 'key-a');

    act(() => {
      result.current.sessions.remove(result.current.sessions.conversations[0]!);
    });
    await waitFor(() => {
      expect(attempts).toBe(1);
    });
    expect(result.current.ask.chatKey).toBe('key-a');
    expect(result.current.ask.turns).toHaveLength(2);
  });
});
