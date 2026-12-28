import { createElement, type ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { nameToReplace, useAutoConversationName } from './useAutoConversationName';

const question = 'How do I rotate the TLS certificate of the LLM gateway without downtime?';
const exchange = [
  { role: 'user', content: question },
  { role: 'assistant', content: 'Run the rotation job, then restart the pods one at a time.' },
];

describe('nameToReplace', () => {
  it('names a chat whose first exchange is complete and whose name is still the automatic one', () => {
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: question.slice(0, 50), chat_history: exchange })).toBe(question.slice(0, 50));
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: question.slice(0, 80), chat_history: exchange })).toBe(question.slice(0, 80));
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: 'New Chat', chat_history: exchange })).toBe('New Chat');
  });

  it('leaves a renamed chat, a chat still answering and a longer chat alone', () => {
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: 'TLS notes', chat_history: exchange })).toBeUndefined();
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: 'New Chat', chat_history: [exchange[0], { role: 'assistant', content: '...', isStreaming: true }] })).toBeUndefined();
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: 'New Chat', chat_history: [exchange[0]] })).toBeUndefined();
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: question.slice(0, 50), chat_history: [...exchange, { role: 'user', content: 'and then?' }, exchange[1]] })).toBeUndefined();
    expect(nameToReplace(undefined)).toBeUndefined();
  });

  it('reads the chat page shape, message_groups, the same way (issue 3471)', () => {
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: question.slice(0, 50), message_groups: exchange })).toBe(question.slice(0, 50));
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: question.slice(0, 50), message_groups: [...exchange, { role: 'user', content: 'and then?' }] })).toBeUndefined();
    expect(nameToReplace({ id: '00000001-0000-4000-8001-000000000000', name: 'TLS notes', message_groups: exchange })).toBeUndefined();
  });
});

describe('useAutoConversationName (issue 3471)', () => {
  const BASE = '/api/v2';
  beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
  afterEach(() => resetGeneratedClient());

  function wrapper({ children }: { readonly children: ReactNode }): ReactNode {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    return createElement(QueryClientProvider, { client }, children);
  }

  it('asks for a title once the live first answer settles, though the stored rows still hold only the question', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.post(`${BASE}/elitea_core/conversation_name/prompt_lib/00000019-0000-4000-8001-000000000000/00003471-0000-4000-8001-000000000000`, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({ name: 'Rotating the gateway certificate', renamed: true });
      }),
    );
    // The page's conversation as it was read when the chat opened: the answer was not stored yet.
    const conversation = { id: '00003471-0000-4000-8001-000000000000', name: question.slice(0, 50), message_groups: [{ role: 'user', content: question }] };
    const forward = vi.fn();
    const { result } = renderHook(() => useAutoConversationName('00000019-0000-4000-8001-000000000000', conversation, forward), { wrapper });

    act(() => result.current([{ id: 'q', role: 'user', content: question }, { id: 'a', role: 'assistant', content: 'Run', isStreaming: true }]));
    expect(bodies).toHaveLength(0);
    act(() => result.current([{ id: 'q', role: 'user', content: question }, { id: 'a', role: 'assistant', content: 'Run the rotation job.' }]));

    await waitFor(() => expect(bodies).toEqual([{ expected_name: question.slice(0, 50) }]));
    // The mirror still reaches the page's other reader (the Browser tab).
    expect(forward).toHaveBeenCalledTimes(2);
  });

  it('does not name the next chat from the previous chat\'s live question', async () => {
    const bodies: unknown[] = [];
    server.use(
      http.post(`${BASE}/elitea_core/conversation_name/prompt_lib/00000019-0000-4000-8001-000000000000/:id`, async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json({ name: 'x', renamed: true });
      }),
    );
    const first = { id: '00000001-0000-4000-8001-000000000000', name: 'Something else', message_groups: [] };
    const { result, rerender } = renderHook(({ conversation }) => useAutoConversationName('00000019-0000-4000-8001-000000000000', conversation), { wrapper, initialProps: { conversation: first } });
    act(() => result.current([{ id: 'q', role: 'user', content: question }, { id: 'a', role: 'assistant', content: 'Run the rotation job.' }]));
    // Chat B, still automatically named after the same text, with its rows not read yet.
    rerender({ conversation: { id: '2', name: question.slice(0, 50), message_groups: [] } });
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(bodies).toEqual([]);
  });
});

