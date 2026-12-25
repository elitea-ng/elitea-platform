/**
 * Issue 3691: switching an agent's version refetched the conversation details
 * (new participants) while the message list kept the page fetched before the
 * agent's turns streamed in. The participants change re-ran the seed, the seed
 * was built from that older page, and it replaced the live transcript: six
 * messages on screen became two until a reload.
 */
import type { ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { beforeEach, describe, expect, it } from 'vitest';

import type { MessageGroupWire } from '@/entities/message';
import type { ChatMessage } from '@/features/chat-messages';
import { configureGeneratedClient } from '@/shared/api/generated/mutator';
import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { server } from '@/test/setup';

import { useChatBoxData, type UseChatBoxDataParams } from './useChatBoxData';

const BASE = '/api/v2';

const PARTICIPANTS_BASE = [
  { id: '00000001-0000-4000-8001-000000000000', entity_name: 'user', entity_meta: { id: '00000009-0000-4000-8001-000000000000' }, meta: { user_name: 'Reader' } },
  { id: '00000002-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000075-0000-4000-8001-000000000000', name: 'agent' }, entity_settings: { version_id: '00000001-0000-4000-8001-000000000000' } },
];
const PARTICIPANTS_V2 = [PARTICIPANTS_BASE[0], { ...PARTICIPANTS_BASE[1], entity_settings: { version_id: '00000002-0000-4000-8001-000000000000' } }];

const FIRST_PAGE = [
  { id: '00000001-0000-4000-8001-000000000000', uuid: 'q1', author_participant_id: '00000001-0000-4000-8001-000000000000', content: 'Who made you?', created_at: '2026-12-14T10:00:00Z' },
  { id: '00000002-0000-4000-8001-000000000000', uuid: 'a1', role: 'assistant', author_participant_id: '00000002-0000-4000-8001-000000000000', reply_to_id: '00000001-0000-4000-8001-000000000000', content: 'OpenAI', created_at: '2026-12-14T10:00:01Z' },
] as unknown as MessageGroupWire[];

const LIVE_AGENT_TURN: readonly ChatMessage[] = [
  { id: 'q2', role: 'user', content: 'Say your seal', createdAt: '2026-12-14T10:01:00Z' },
  { id: 'a2', role: 'assistant', name: 'agent', content: 'Seal: VER-BASE-6001', createdAt: '2026-12-14T10:01:01Z' },
] as unknown as readonly ChatMessage[];

function params(participants: unknown[], messageGroups: MessageGroupWire[]): UseChatBoxDataParams {
  return {
    conversationId: '00000095-0000-4000-8001-000000000000',
    conversationUuid: 'conversation-95',
    participants,
    messageGroups,
    activeParticipant: undefined,
    projectId: '00000019-0000-4000-8001-000000000000',
    userId: '00000009-0000-4000-8001-000000000000',
    userName: 'Reader',
    userAvatar: undefined,
    isAgentsPage: false,
    conversationIsPlayingBack: false,
  };
}

function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return (
    <QueryClientProvider client={client}>
      <SocketClientContext.Provider value={createTestSocketClient()}>{children}</SocketClientContext.Provider>
    </QueryClientProvider>
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/configurations/models/:projectId`, () => HttpResponse.json({ items: [], default_model_name: '' })),
    http.get(`${BASE}/elitea_core/message_traces/prompt_lib/:projectId/:conversationId`, () => HttpResponse.json({ items: [], total: 0 })),
  );
});

describe('useChatBoxData history re-seed', () => {
  it('keeps the live transcript when only the participants change (issue 3691)', () => {
    const { result, rerender } = renderHook((props: UseChatBoxDataParams) => useChatBoxData(props), {
      wrapper,
      initialProps: params(PARTICIPANTS_BASE, FIRST_PAGE),
    });
    expect(result.current.messageList.messages).toHaveLength(2);

    // The agent's turn streams in; the message-list query is not refetched.
    act(() => {
      result.current.setChatHistory((history) => [...history, ...LIVE_AGENT_TURN]);
    });
    expect(result.current.messageList.messages).toHaveLength(4);

    // The version switch refetches the details only: new participants, same page.
    rerender(params(PARTICIPANTS_V2, FIRST_PAGE));

    expect(result.current.messageList.messages).toHaveLength(4);
    expect(result.current.messageList.messages.slice(2).map((message) => message.id)).toStrictEqual(['q2', 'a2']);
  });

  it('still re-seeds when the message page itself changes', () => {
    const { result, rerender } = renderHook((props: UseChatBoxDataParams) => useChatBoxData(props), {
      wrapper,
      initialProps: params(PARTICIPANTS_BASE, FIRST_PAGE),
    });
    act(() => {
      result.current.setChatHistory((history) => [...history, ...LIVE_AGENT_TURN]);
    });

    // A cleared history is a new (empty) page from the server; one with a row
    // removed is the page a delete leaves behind.
    rerender(params(PARTICIPANTS_BASE, FIRST_PAGE.slice(0, 1)));

    expect(result.current.messageList.messages).toHaveLength(1);
  });
});
