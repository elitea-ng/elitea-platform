import { createElement, type ReactNode } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook as renderBare, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, EliteaApiError, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '@/test/setup';

import { useChatBoxSkillsMenu as useMenu } from './useChatBoxSkillsMenu';
import type { ChatBoxPinnableSkills, NewChatConversation } from './useChatBoxSkillsMenu';

const useChatBoxSkillsMenu = (skill: ChatBoxPinnableSkills, onError: (message: string) => void, newChat?: NewChatConversation) => useMenu(skill, onError, { projectId: '00000005-0000-4000-8001-000000000000', newChat });

function renderHook<T>(hook: () => T) {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return renderBare(hook, { wrapper: ({ children }: { readonly children: ReactNode }) => createElement(QueryClientProvider, { client }, children) });
}

function skillState(overrides: Partial<ChatBoxPinnableSkills> = {}): ChatBoxPinnableSkills {
  return {
    pinnableSkills: [
      { skillId: '00000007-0000-4000-8001-000000000000', name: 'DeployCheck', pinned: false },
      { skillId: '00000008-0000-4000-8001-000000000000', name: 'Release notes', pinned: true },
    ],
    pinSkill: vi.fn(() => Promise.resolve()),
    unpinSkill: vi.fn(() => Promise.resolve()),
    ...overrides,
  };
}

beforeEach(() => { configureGeneratedClient({ baseUrl: '/api/v2' }); });
afterEach(() => { resetGeneratedClient(); });

/** ADR-0050 amendment 3, decision 9: a pick in + -> Skills pins the skill to the conversation. */
describe('useChatBoxSkillsMenu', () => {
  it('offers nothing to a participant that takes no skills', () => {
    const { result } = renderHook(() => useChatBoxSkillsMenu(skillState({ pinnableSkills: undefined }), vi.fn()));
    expect(result.current).toBeUndefined();
  });

  it('lists the skills, pinned ones switched on', () => {
    const { result } = renderHook(() => useChatBoxSkillsMenu(skillState(), vi.fn()));
    expect(result.current?.items).toEqual([
      { id: '00000007-0000-4000-8001-000000000000', name: 'DeployCheck', pinned: false },
      { id: '00000008-0000-4000-8001-000000000000', name: 'Release notes', pinned: true },
    ]);
  });

  it('carries each skill’s argument hint to its row (issue 3895, client contract 1.134)', () => {
    const { result } = renderHook(() =>
      useChatBoxSkillsMenu(skillState({ pinnableSkills: [{ skillId: '00000007-0000-4000-8001-000000000000', name: 'DeployCheck', pinned: false, argumentHint: '[environment]' }, { skillId: '00000008-0000-4000-8001-000000000000', name: 'Release notes' }] }), vi.fn()),
    );
    expect(result.current?.items).toEqual([
      { id: '00000007-0000-4000-8001-000000000000', name: 'DeployCheck', pinned: false, argumentHint: '[environment]' },
      { id: '00000008-0000-4000-8001-000000000000', name: 'Release notes', pinned: false },
    ]);
  });

  it('pins an unpinned skill and unpins a pinned one', async () => {
    const state = skillState();
    const { result } = renderHook(() => useChatBoxSkillsMenu(state, vi.fn()));

    act(() => result.current?.onToggle({ id: '00000007-0000-4000-8001-000000000000', name: 'DeployCheck', pinned: false }));
    await waitFor(() => expect(state.pinSkill).toHaveBeenCalledWith({ skillId: '00000007-0000-4000-8001-000000000000' }));

    act(() => result.current?.onToggle({ id: '00000008-0000-4000-8001-000000000000', name: 'Release notes', pinned: true }));
    await waitFor(() => expect(state.unpinSkill).toHaveBeenCalledWith({ skillId: '00000008-0000-4000-8001-000000000000' }));
  });

  it('says why the server refused a pin', async () => {
    const refusal = new EliteaApiError({ kind: 'http', status: 409, body: { error: 'limit' } } as never);
    const onError = vi.fn();
    const state = skillState({ pinSkill: vi.fn(() => Promise.reject(refusal)) });
    const { result } = renderHook(() => useChatBoxSkillsMenu(state, onError));

    act(() => result.current?.onToggle({ id: '00000007-0000-4000-8001-000000000000', name: 'DeployCheck', pinned: false }));

    await waitFor(() => expect(onError).toHaveBeenCalledWith('A conversation holds at most five skills. Remove one to add another.'));
  });

  it('offers nothing while a conversation loads: there is nothing to pin to yet', () => {
    const { result } = renderHook(() => useChatBoxSkillsMenu(skillState({ pinSkill: undefined, unpinSkill: undefined }), vi.fn()));
    expect(result.current).toBeUndefined();
  });

  it('creates the conversation of a new chat, pins the skill to it, then opens it (issue 4059)', async () => {
    const order: string[] = [];
    server.use(http.post('*/conversation_skills/prompt_lib/00000005-0000-4000-8001-000000000000/new-uuid', async ({ request }) => {
      order.push(JSON.stringify(await request.json()));
      return HttpResponse.json({ id: '00000001-0000-4000-8001-000000000000', skill_id: '00000007-0000-4000-8001-000000000000' }, { status: 201 });
    }));
    const newChat = { create: vi.fn(() => Promise.resolve({ id: '00000009-0000-4000-8001-000000000000', uuid: 'new-uuid' })), onCreated: vi.fn(() => { order.push('opened'); }) };
    const { result } = renderHook(() => useChatBoxSkillsMenu(skillState({ pinSkill: undefined, unpinSkill: undefined }), vi.fn(), newChat));
    expect(result.current?.items).toHaveLength(2);

    act(() => result.current?.onToggle({ id: '00000007-0000-4000-8001-000000000000', name: 'DeployCheck', pinned: false }));

    await waitFor(() => expect(newChat.onCreated).toHaveBeenCalledWith({ id: '00000009-0000-4000-8001-000000000000', uuid: 'new-uuid' }));
    expect(order).toEqual(['{"skill_id":"00000007-0000-4000-8001-000000000000"}', 'opened']);
  });
});
