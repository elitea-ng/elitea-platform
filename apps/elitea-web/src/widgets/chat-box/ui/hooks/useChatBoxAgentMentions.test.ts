/**
 * The composer's agent addressing (ADR-0050 7c, issue 1612): which agents
 * "@" and "#" offer, how an "@" row says it is an agent, which mentions are
 * highlighted, and who "To:" says answers an unaddressed message.
 */
import { describe, expect, it } from 'vitest';

import { matchingAgents } from '../ChatBoxPopups';
import { floorTarget } from '../ChatBoxFloorTarget';
import { resolveTargetParticipant } from './useChatBoxSend.helpers';
import { resolvedTarget } from './useChatBoxSend.floor';
import { agentCandidates, agentMentionRanges, agentOfCandidate, canAddressAgents, conversationAgents } from './useChatBoxAgentMentions';

const PARTICIPANTS = [
  { id: '00000001-0000-4000-8001-000000000000', entity_name: 'user', meta: { user_name: 'Reader' } },
  { id: '00000012-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { name: 'release-bot' }, persona: { display_name: 'Mira' } },
  { id: '00000013-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { name: 'CI Doctor' } },
  { id: '00000014-0000-4000-8001-000000000000', entity_name: 'toolkit', entity_meta: { name: 'github' } },
];

describe('conversationAgents', () => {
  it('lists the application participants by persona name, else agent name', () => {
    expect(conversationAgents(PARTICIPANTS)).toEqual([
      { participantId: '00000012-0000-4000-8001-000000000000', name: 'Mira' },
      { participantId: '00000013-0000-4000-8001-000000000000', name: 'CI Doctor' },
    ]);
    expect(canAddressAgents(conversationAgents(PARTICIPANTS), PARTICIPANTS)).toBe(true);
  });

  it('can address the one agent of a mixed conversation, but not of a one-person chat', () => {
    const mixed = [{ id: '00000001-0000-4000-8001-000000000000', entity_name: 'user' }, { id: '00000002-0000-4000-8001-000000000000', entity_name: 'user' }, { id: '00000012-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { name: 'Clarifier' } }];
    expect(canAddressAgents(conversationAgents(mixed), mixed)).toBe(true);
    expect(canAddressAgents(conversationAgents(mixed.slice(1)), mixed.slice(1))).toBe(false);
    expect(canAddressAgents([], mixed)).toBe(false);
  });

  it('marks agent rows of the "@" list so a pick is not taken for a person', () => {
    const [row] = agentCandidates(conversationAgents(PARTICIPANTS));
    expect(agentOfCandidate(row)).toEqual({ participantId: '00000012-0000-4000-8001-000000000000', name: 'Mira' });
    expect(agentOfCandidate({ id: '7', name: 'Reader' })).toBeUndefined();
  });

  it('filters the "#" list by the typed query', () => {
    expect(matchingAgents(conversationAgents(PARTICIPANTS), '#ci').map((agent) => agent.name)).toEqual(['CI Doctor']);
    expect(matchingAgents(conversationAgents(PARTICIPANTS), '#zzz')).toEqual([]);
  });
});

describe('agentMentionRanges', () => {
  it('highlights whole-word mentions of the chosen agents only', () => {
    const chosen = [{ participantId: '00000013-0000-4000-8001-000000000000', name: 'CI Doctor' }];
    expect(agentMentionRanges('ask #CI Doctor and @CI Doctors', chosen)).toEqual([{ start: 4, end: 14 }]);
  });
});

describe('floorTarget', () => {
  const agents = conversationAgents(PARTICIPANTS);
  const input = { agents, target: undefined };

  it('names the lead when the floor has one', () => {
    const meta = { floor: { policy: 'lead', lead_participant_id: '00000013-0000-4000-8001-000000000000' } };
    expect(floorTarget({ ...input, meta, target: resolvedTarget(PARTICIPANTS[1]) })).toEqual({ agent: { participantId: '00000013-0000-4000-8001-000000000000', name: 'CI Doctor' }, isLead: true });
  });

  it('otherwise names the selected or sticky agent', () => {
    expect(floorTarget({ ...input, meta: {}, target: resolvedTarget(PARTICIPANTS[1]) })?.agent.name).toBe('Mira');
    expect(floorTarget({ ...input, meta: {}, target: resolvedTarget(resolveTargetParticipant(undefined, PARTICIPANTS, '00000013-0000-4000-8001-000000000000')) })?.agent.name).toBe('CI Doctor');
  });

  it('names no one for a target row with no positive id (issue 1859)', () => {
    expect(floorTarget({ ...input, meta: {}, target: resolvedTarget({ id: 0, entity_name: 'application' }) })).toBeUndefined();
  });

  it('names no one when nothing decides it, or with a single agent', () => {
    expect(floorTarget({ ...input, meta: {} })).toBeUndefined();
    expect(floorTarget({ ...input, agents: agents.slice(0, 1), meta: {} })).toBeUndefined();
  });
});

describe('queuedSend', () => {
  it('addresses a queued message from its own text, whatever the composer holds now', async () => {
    const { renderHook } = await import('@testing-library/react');
    const { useChatBoxMentions } = await import('./useChatBoxMentions');
    const sent: unknown[] = [];
    const sendQuestion = (params: unknown) => { sent.push(params); return Promise.resolve({ success: true }); };
    const state = { onInputChange: () => undefined, combinedHighlightRanges: [], skill: {}, keyDown: {} } as never;
    const { result } = renderHook(() => useChatBoxMentions({ state, onChangeParticipant: undefined, participants: PARTICIPANTS, sendQuestion }));
    await result.current.queuedSend({ question: 'please #CI Doctor', attachments: [] });
    await result.current.queuedSend({ question: 'no one', attachments: [] });
    expect(sent).toEqual([
      { question: 'please #CI Doctor', attachments: [], addressedTo: ['00000013-0000-4000-8001-000000000000'] },
      { question: 'no one', attachments: [], addressedTo: [] },
    ]);
  });

  it('addresses the one agent of a mixed conversation by name (3 people and "Clarifier")', async () => {
    const { renderHook } = await import('@testing-library/react');
    const { useChatBoxMentions } = await import('./useChatBoxMentions');
    const sent: { addressedTo?: string[] }[] = [];
    const sendQuestion = (params: { addressedTo?: string[] }) => { sent.push(params); return Promise.resolve({ success: true }); };
    const state = { onInputChange: () => undefined, combinedHighlightRanges: [], skill: {}, keyDown: {} } as never;
    const mixed = [
      { id: '00000001-0000-4000-8001-000000000000', entity_name: 'user' }, { id: '00000002-0000-4000-8001-000000000000', entity_name: 'user' }, { id: '00000003-0000-4000-8001-000000000000', entity_name: 'user' },
      { id: '00000012-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { name: 'Clarifier' } },
    ];
    const { result } = renderHook(() => useChatBoxMentions({ state, onChangeParticipant: undefined, participants: mixed, sendQuestion: sendQuestion as never }));
    await result.current.queuedSend({ question: '@Clarifier @Aksana check this', attachments: [] });
    await result.current.queuedSend({ question: '@Aksana check this', attachments: [] });
    expect(sent.map((s) => s.addressedTo)).toEqual([['00000012-0000-4000-8001-000000000000'], []]);
  });
});
