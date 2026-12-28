import type { RefObject } from 'react';
import { act, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { Participant } from '@/entities/participant';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../../__tests__/testUtils';
import type { ChatInputHandle } from '../chatInputHandle';

import { useChatSkillMention } from './useChatSkillMention';

const BASE = '/api/v2';

class FakeChatInput implements ChatInputHandle {
  content = '';
  cursor: number | null = null;

  getInputContent(): string {
    return this.content;
  }

  getCursorPosition(): number | null {
    return this.cursor;
  }

  replaceRange(start: number, end: number, replacement: string): void {
    this.content = this.content.slice(0, start) + replacement + this.content.slice(end);
    this.cursor = start + replacement.length;
  }
}

function makeRef(): RefObject<ChatInputHandle | null> {
  return { current: new FakeChatInput() };
}

const AGENT_PARTICIPANT: Participant = {
  id: 'part-1',
  entityName: 'application',
  entityMeta: { id: 'app-1', projectId: 'proj-1' },
  entitySettings: { versionId: '00000042-0000-4000-8001-000000000000' },
  meta: { name: 'My Agent' },
};

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  resetGeneratedClient();
});

function mockSkills(items: readonly { id: string; name: string; description?: string; user_invocable?: boolean; argument_hint?: string }[]): void {
  server.use(
    http.get(`${BASE}/elitea_core/application_skills/prompt_lib/proj-1/00000042-0000-4000-8001-000000000000`, () =>
      HttpResponse.json({
        items: items.map((s) => ({ project_id: 'proj-1', type: 'skill', is_default: false, created_at: 't', updated_at: 't', ...s })),
        total: items.length,
        page: 0,
        page_size: 20,
        total_pages: 1,
      }),
    ),
  );
}

describe('useChatSkillMention', () => {
  it('does not fetch skills when the active participant is not an agent', () => {
    const chatInput = makeRef();
    const nonAgent: Participant = { id: 'part-2', entityName: 'toolkit', entityMeta: { id: 'tk-1', projectId: 'proj-1' } };
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: nonAgent }));
    expect(result.current.filteredItems).toEqual([]);
    expect(result.current.hasMentionableSkills).toBe(false);
  });

  it('offers the "~" picker (hasMentionableSkills) only once an agent with skills is active (#2017)', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }]);
    const chatInput = makeRef();
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));
    await waitFor(() => expect(result.current.hasMentionableSkills).toBe(true));
  });

  it('has no mentionable skills for an agent whose version carries none', async () => {
    mockSkills([]);
    const chatInput = makeRef();
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(result.current.hasMentionableSkills).toBe(false);
  });

  it('loads and sorts the agent version’s skills alphabetically', async () => {
    mockSkills([
      { id: 's-2', name: 'Zeta', description: 'z' },
      { id: 's-1', name: 'Alpha', description: 'a' },
    ]);
    const chatInput = makeRef();
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));

    await waitFor(() => expect(result.current.filteredItems).toHaveLength(0)); // idle: nothing typed yet, filteredItems mirrors idle mentionableItems only once "~"-triggered

    act(() => result.current.onSkillInputChange('~'));
    await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Alpha', 'Zeta']));
    expect(result.current.skillPhase).toBe('items');
  });

  it('falls back to fallbackAppVersionId when entitySettings.versionId is absent', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }]);
    const chatInput = makeRef();
    const participantNoVersion: Participant = { id: 'part-3', entityName: 'application', entityMeta: { id: 'app-1', projectId: 'proj-1' }, meta: { name: 'Agent' } };
    const { result } = renderHookWithProviders(() =>
      useChatSkillMention({ chatInput, activeParticipant: participantNoVersion, fallbackAppVersionId: '00000042-0000-4000-8001-000000000000' }),
    );
    act(() => result.current.onSkillInputChange('~'));
    await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Alpha']));
  });

  it('falls back to fallbackAppVersionId when entitySettings.versionId is 0 (falsy-check parity, not nullish — the agent-editor test-chat scenario)', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }]);
    const chatInput = makeRef();
    const participantVersionZero: Participant = {
      id: 'part-4',
      entityName: 'application',
      entityMeta: { id: 'app-1', projectId: 'proj-1' },
      entitySettings: {},
      meta: { name: 'Agent' },
    };
    const { result } = renderHookWithProviders(() =>
      useChatSkillMention({ chatInput, activeParticipant: participantVersionZero, fallbackAppVersionId: '00000042-0000-4000-8001-000000000000' }),
    );
    act(() => result.current.onSkillInputChange('~'));
    await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Alpha']));
  });

  it('detects "~query" only when preceded by whitespace/start-of-text, and filters by query', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }, { id: 's-2', name: 'Beta' }]);
    const chatInput = makeRef();
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));

    act(() => result.current.onSkillInputChange('x~al'));
    expect(result.current.skillPhase).toBe('idle');

    act(() => result.current.onSkillInputChange('~al'));
    await waitFor(() => expect(result.current.skillPhase).toBe('items'));
    await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Alpha']));
  });

  it('onSelectSkill replaces the "~query" fragment and resets', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }]);
    const chatInput = makeRef();
    const handle = chatInput.current as FakeChatInput;
    handle.content = '~al';
    handle.cursor = 3;
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));

    act(() => result.current.onSkillInputChange('~al'));
    await waitFor(() => expect(result.current.filteredItems).toHaveLength(1));

    act(() => result.current.onSelectSkill(result.current.filteredItems[0]!));
    expect(handle.content).toBe('~Alpha ');
    expect(result.current.skillPhase).toBe('idle');
  });

  it('offers the picked skill’s argument hint for the text the pick inserted, in a new or an existing chat (#4501)', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha', argument_hint: '[file]' }, { id: 's-2', name: 'Beta' }]);
    for (const conversationId of [undefined, 'conv-1']) {
      const chatInput = makeRef();
      const handle = chatInput.current as FakeChatInput;
      handle.content = '~al';
      handle.cursor = 3;
      const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, conversationId }));
      act(() => result.current.onSkillInputChange('~al'));
      await waitFor(() => expect(result.current.filteredItems).toHaveLength(1));
      act(() => result.current.onSelectSkill(result.current.filteredItems[0]!));
      expect(result.current.argumentHintFor(handle.content)).toBe('[file]');
      expect(result.current.argumentHintFor(`${handle.content}x`)).toBeUndefined();
      expect(result.current.argumentHintFor('~Beta ')).toBeUndefined();
    }
  });

  it('ArrowDown/ArrowUp/Enter navigate and select via onSkillKeyDown', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }, { id: 's-2', name: 'Beta' }]);
    const chatInput = makeRef();
    const handle = chatInput.current as FakeChatInput;
    handle.content = '~';
    handle.cursor = 1;
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));

    act(() => result.current.onSkillInputChange('~'));
    await waitFor(() => expect(result.current.filteredItems).toHaveLength(2));

    const preventDefault = () => {};
    act(() => result.current.onSkillKeyDown({ key: 'ArrowDown', preventDefault }));
    expect(result.current.highlightedIndex).toBe(1);
    act(() => result.current.onSkillKeyDown({ key: 'Enter', preventDefault }));
    expect(handle.content).toBe('~Beta ');
    expect(result.current.skillPhase).toBe('idle');
  });

  it('Escape resets the mention', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }]);
    const chatInput = makeRef();
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));
    act(() => result.current.onSkillInputChange('~a'));
    await waitFor(() => expect(result.current.filteredItems).toHaveLength(1));
    const preventDefault = vi.fn();
    act(() => result.current.onSkillKeyDown({ key: 'Escape', preventDefault }));
    expect(result.current.skillPhase).toBe('idle');
    // The press closed the list, so it is never the first of an Esc Esc stop (issue 3555).
    expect(preventDefault).toHaveBeenCalledOnce();
  });

  it('Escape closes the list when no skill matches the query (issue 3555)', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }]);
    const chatInput = makeRef();
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));
    act(() => result.current.onSkillInputChange('~a'));
    await waitFor(() => expect(result.current.filteredItems).toHaveLength(1));
    act(() => result.current.onSkillInputChange('~zz'));
    await waitFor(() => expect(result.current.filteredItems).toHaveLength(0));
    expect(result.current.skillPhase).toBe('items');
    const preventDefault = vi.fn();
    act(() => result.current.onSkillKeyDown({ key: 'Escape', preventDefault }));
    expect(result.current.skillPhase).toBe('idle');
    expect(preventDefault).toHaveBeenCalledOnce();
  });

  it('computes skillHighlightRanges and committedMentions from the input text', async () => {
    mockSkills([{ id: 's-1', name: 'Alpha' }]);
    const chatInput = makeRef();
    const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT }));

    // Seed mentionableItems by opening the dropdown once, then simulate the
    // final committed text (as if a selection already replaced the fragment).
    act(() => result.current.onSkillInputChange('~a'));
    await waitFor(() => expect(result.current.filteredItems).toHaveLength(1));
    act(() => result.current.onSkillInputChange('~Alpha hello'));

    expect(result.current.skillHighlightRanges).toEqual([{ start: 0, end: 6 }]);
    expect(result.current.committedMentions).toEqual([{ name: 'Alpha' }]);
  });

  describe('project skills', () => {
    function mockProjectSkills(
      items: readonly { id: string; name: string; description?: string; user_invocable?: boolean; argument_hint?: string }[],
      seen?: { count: number },
    ): void {
      server.use(
        http.get(`${BASE}/elitea_core/skills/prompt_lib/proj-1`, () => {
          if (seen) seen.count += 1;
          return HttpResponse.json({ items, total: items.length, page: 1, page_size: 100, total_pages: 1 });
        }),
      );
    }

    it('lists the version’s skills first, then the project’s others, leaving out names the version carries', async () => {
      mockSkills([{ id: 's-1', name: 'Alpha' }, { id: 's-2', name: 'Zeta' }]);
      mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage', description: 't' }, { id: '00000007-0000-4000-8001-000000000000', name: 'alpha' }, { id: '00000008-0000-4000-8001-000000000000', name: 'Build' }]);
      const chatInput = makeRef();
      const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, projectId: 'proj-1' }));

      act(() => result.current.onSkillInputChange('~'));
      await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Alpha', 'Zeta', 'Build', 'Triage']));
      expect(result.current.filteredItems.map((i) => i.isProject)).toEqual([false, false, true, true]);
    });

    it('reads the project’s skills when an agent’s composer mounts, so a pasted ~Name resolves without the menu', async () => {
      mockSkills([{ id: 's-1', name: 'Alpha' }]);
      const seen = { count: 0 };
      mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage' }], seen);
      const chatInput = makeRef();
      const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, projectId: 'proj-1' }));

      await waitFor(() => expect(seen.count).toBe(1));
      expect(result.current.skillPhase).toBe('idle');
      await waitFor(() => expect(result.current.projectSkillIdsFor('please ~Triage this')).toEqual(['00000009-0000-4000-8001-000000000000']));
    });

    it('answers null for a ~ while the project’s skills are not read, and resolveProjectSkillIds reads them', async () => {
      mockSkills([]);
      server.use(http.get(`${BASE}/elitea_core/skills/prompt_lib/proj-1`, () => HttpResponse.json({ error: 'down' }, { status: 500 })));
      const chatInput = makeRef();
      const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, projectId: 'proj-1' }));

      expect(result.current.projectSkillIdsFor('no skills named here')).toEqual([]);
      expect(result.current.projectSkillIdsFor('use ~Triage')).toBeNull();
      await expect(result.current.resolveProjectSkillIds('use ~Triage')).rejects.toBeDefined();

      mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage' }]);
      await expect(result.current.resolveProjectSkillIds('use ~Triage')).resolves.toEqual(['00000009-0000-4000-8001-000000000000']);
    });

    it('offers the project skills in a chat with no active participant (a model chat answers it)', async () => {
      mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage' }]);
      const chatInput = makeRef();
      const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: null, projectId: 'proj-1' }));
      await waitFor(() => expect(result.current.hasMentionableSkills).toBe(true));
      act(() => result.current.onSkillInputChange('~'));
      await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Triage']));
    });

    it('offers no project skills to a participant that is not an agent', () => {
      const seen = { count: 0 };
      mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage' }], seen);
      const chatInput = makeRef();
      const nonAgent: Participant = { id: 'part-2', entityName: 'toolkit', entityMeta: { id: 'tk-1', projectId: 'proj-1' } };
      const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: nonAgent, projectId: 'proj-1' }));
      act(() => result.current.onSkillInputChange('~'));
      expect(result.current.filteredItems).toEqual([]);
      expect(seen.count).toBe(0);
    });

    it('projectSkillIdsFor answers the ids of the project skills the text mentions, once each, and nothing for the version’s', async () => {
      mockSkills([{ id: 's-1', name: 'Alpha' }]);
      mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage' }, { id: '00000008-0000-4000-8001-000000000000', name: 'Build' }]);
      const chatInput = makeRef();
      const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, projectId: 'proj-1' }));
      act(() => result.current.onSkillInputChange('~'));
      await waitFor(() => expect(result.current.filteredItems).toHaveLength(3));

      expect(result.current.projectSkillIdsFor('use ~Alpha then ~Triage and ~Triage, also ~Build')).toEqual(['00000009-0000-4000-8001-000000000000', '00000008-0000-4000-8001-000000000000']);
      expect(result.current.projectSkillIdsFor('only ~Alpha')).toEqual([]);
      expect(result.current.projectSkillIdsFor('~Unknown and Triage without a sigil')).toEqual([]);
    });

    /** Issue 3895 (client contract 1.134): `user-invocable: false` hides a skill from the menus; `argument-hint` is shown. */
    describe('frontmatter invocation', () => {
      it('leaves out the agent’s and the project’s skills that say user_invocable false, and carries each hint', async () => {
        mockSkills([
          { id: 's-1', name: 'Alpha', argument_hint: '[file]' },
          { id: 's-2', name: 'Hidden', user_invocable: false },
        ]);
        mockProjectSkills([
          { id: '00000009-0000-4000-8001-000000000000', name: 'Triage', argument_hint: '[ticket] [priority]' },
          { id: '00000008-0000-4000-8001-000000000000', name: 'Internal', user_invocable: false, argument_hint: '[x]' },
        ]);
        const chatInput = makeRef();
        const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, projectId: 'proj-1' }));

        act(() => result.current.onSkillInputChange('~'));
        await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Alpha', 'Triage']));
        expect(result.current.filteredItems.map((i) => i.argumentHint)).toEqual(['[file]', '[ticket] [priority]']);
        // A typed ~Name of a hidden project skill is not sent by id.
        expect(result.current.projectSkillIdsFor('use ~Internal and ~Triage')).toEqual(['00000009-0000-4000-8001-000000000000']);
      });

      it('offers every skill, with no hint, when the server sends neither field (a server before 1.134)', async () => {
        mockSkills([{ id: 's-1', name: 'Alpha' }]);
        mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage' }]);
        const chatInput = makeRef();
        const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, projectId: 'proj-1' }));

        act(() => result.current.onSkillInputChange('~'));
        await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Alpha', 'Triage']));
        expect(result.current.filteredItems.every((i) => i.argumentHint === undefined)).toBe(true);
      });

      it('leaves a hidden skill out of the + menu’s Skills unless it is already pinned, so a pin can still be switched off', async () => {
        mockSkills([]);
        mockProjectSkills([
          { id: '00000009-0000-4000-8001-000000000000', name: 'Triage', argument_hint: '[ticket]' },
          { id: '00000008-0000-4000-8001-000000000000', name: 'Internal', user_invocable: false },
          { id: '00000007-0000-4000-8001-000000000000', name: 'Pinned hidden', user_invocable: false },
        ]);
        server.use(
          http.get(`${BASE}/elitea_core/conversation_skills/prompt_lib/proj-1/00000055-0000-4000-8001-000000000000`, () =>
            HttpResponse.json({
              rows: [{ id: '00000001-0000-4000-8001-000000000000', kind: 'skill', skill_id: '00000007-0000-4000-8001-000000000000', name: 'Pinned hidden', description: '', available: true, trust: { foreign: false, state: 'trusted' }, pinned_by: '00000001-0000-4000-8001-000000000000', pinned_at: '2026-12-15T00:00:00Z' }],
              total: 1,
              max: 5,
              model_skills: true,
            }),
          ),
        );
        const chatInput = makeRef();
        const { result } = renderHookWithProviders(() =>
          useChatSkillMention({ chatInput, activeParticipant: AGENT_PARTICIPANT, projectId: 'proj-1', conversationId: '00000055-0000-4000-8001-000000000000' }),
        );

        await waitFor(() => expect(result.current.pinnableSkills?.map((i) => [i.name, i.pinned])).toEqual([['Pinned hidden', true], ['Triage', false]]));
        expect(result.current.pinnableSkills?.find((i) => i.name === 'Triage')?.argumentHint).toBe('[ticket]');
        act(() => result.current.onSkillInputChange('~'));
        await waitFor(() => expect(result.current.filteredItems.map((i) => i.name)).toEqual(['Triage']));
      });

      it('lists the project skills for the "+" menu in a new chat too (issue 4059)', async () => {
        mockSkills([]);
        mockProjectSkills([{ id: '00000009-0000-4000-8001-000000000000', name: 'Triage' }]);
        const chatInput = makeRef();
        const { result } = renderHookWithProviders(() => useChatSkillMention({ chatInput, activeParticipant: null, projectId: 'proj-1' }));
        await waitFor(() => expect(result.current.pinnableSkills?.map((i) => [i.name, i.pinned])).toEqual([['Triage', false]]));
        expect(result.current.pinSkill).toBeUndefined();
      });
    });
  });
});
