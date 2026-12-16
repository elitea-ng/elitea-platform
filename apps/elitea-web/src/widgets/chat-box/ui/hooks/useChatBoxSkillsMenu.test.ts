import { act, renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { EliteaApiError } from '@/shared/api/generated/mutator';

import { useChatBoxSkillsMenu } from './useChatBoxSkillsMenu';
import type { ChatBoxPinnableSkills } from './useChatBoxSkillsMenu';

function skillState(overrides: Partial<ChatBoxPinnableSkills> = {}): ChatBoxPinnableSkills {
  return {
    pinnableSkills: [
      { skillId: '7', name: 'DeployCheck', pinned: false },
      { skillId: '8', name: 'Release notes', pinned: true },
    ],
    pinSkill: vi.fn(() => Promise.resolve()),
    unpinSkill: vi.fn(() => Promise.resolve()),
    ...overrides,
  };
}

/** ADR-0050 amendment 3, decision 9: a pick in + -> Skills pins the skill to the conversation. */
describe('useChatBoxSkillsMenu', () => {
  it('offers nothing when nothing can be pinned (no saved conversation)', () => {
    const { result } = renderHook(() => useChatBoxSkillsMenu(skillState({ pinnableSkills: undefined }), vi.fn()));
    expect(result.current).toBeUndefined();
  });

  it('lists the skills, pinned ones switched on', () => {
    const { result } = renderHook(() => useChatBoxSkillsMenu(skillState(), vi.fn()));
    expect(result.current?.items).toEqual([
      { id: '7', name: 'DeployCheck', pinned: false },
      { id: '8', name: 'Release notes', pinned: true },
    ]);
  });

  it('carries each skill’s argument hint to its row (issue 3895, client contract 1.134)', () => {
    const { result } = renderHook(() =>
      useChatBoxSkillsMenu(skillState({ pinnableSkills: [{ skillId: '7', name: 'DeployCheck', pinned: false, argumentHint: '[environment]' }, { skillId: '8', name: 'Release notes' }] }), vi.fn()),
    );
    expect(result.current?.items).toEqual([
      { id: '7', name: 'DeployCheck', pinned: false, argumentHint: '[environment]' },
      { id: '8', name: 'Release notes', pinned: false },
    ]);
  });

  it('pins an unpinned skill and unpins a pinned one', async () => {
    const state = skillState();
    const { result } = renderHook(() => useChatBoxSkillsMenu(state, vi.fn()));

    act(() => result.current?.onToggle({ id: '7', name: 'DeployCheck', pinned: false }));
    await waitFor(() => expect(state.pinSkill).toHaveBeenCalledWith({ skillId: '7' }));

    act(() => result.current?.onToggle({ id: '8', name: 'Release notes', pinned: true }));
    await waitFor(() => expect(state.unpinSkill).toHaveBeenCalledWith({ skillId: '8' }));
  });

  it('says why the server refused a pin', async () => {
    const refusal = new EliteaApiError({ kind: 'http', status: 409, body: { error: 'limit' } } as never);
    const onError = vi.fn();
    const state = skillState({ pinSkill: vi.fn(() => Promise.reject(refusal)) });
    const { result } = renderHook(() => useChatBoxSkillsMenu(state, onError));

    act(() => result.current?.onToggle({ id: '7', name: 'DeployCheck', pinned: false }));

    await waitFor(() => expect(onError).toHaveBeenCalledWith('A conversation holds at most five skills. Remove one to add another.'));
  });
});
