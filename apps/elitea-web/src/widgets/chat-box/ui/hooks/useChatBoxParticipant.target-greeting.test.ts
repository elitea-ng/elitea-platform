/**
 * Issue 3551: "Chat with agent" opens a chat with NO active participant. The send
 * and "To:" resolve to the conversation's only agent, but the greeting read the
 * active participant's details, so the welcome message and the starters never
 * showed. The greeting now follows the resolved target, like the attachments gate.
 */
import { renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { useChatBoxParticipant } from './useChatBoxParticipant';

const detailsFor = vi.hoisted(() => vi.fn<(participant: Record<string, unknown> | null) => Record<string, unknown>>());

vi.mock('@/features/chat-participants', () => ({
  useActiveParticipantDetails: ({ activeParticipant }: { activeParticipant?: Record<string, unknown> | null }) => ({
    activeParticipantDetails: detailsFor(activeParticipant ?? null),
    isLoadingDetails: false,
    isDetailsFailed: false,
    refetchParticipantDetails: () => Promise.resolve(),
  }),
}));

vi.mock('@/features/chat-messages', () => ({ useParticipantName: () => 'Elitea' }));

const agent = { id: 41, entity_name: 'application', entity_meta: { id: 285, project_id: 18 }, meta: { name: 'Greeter' } };
const agentDetails = {
  id: '285',
  version_details: {
    welcome_message: 'Hi from the greeter',
    conversation_starters: ['Say hello', 'Tell me a fact', 'Give me a tip', 'Summarise yourself'],
  },
};

describe('useChatBoxParticipant greeting (issue 3551)', () => {
  beforeEach(() => {
    detailsFor.mockReset();
    detailsFor.mockImplementation((participant) => (participant === null ? {} : agentDetails));
  });

  it('shows the resolved agent greeting when nothing is picked as active', () => {
    const { result } = renderHook(() =>
      useChatBoxParticipant({
        activeParticipant: undefined,
        conversationParticipants: [agent],
        target: { participant: agent, participantId: 41 },
        isAgentsPage: false,
      }),
    );
    expect(result.current.welcomeMessage).toBe('Hi from the greeter');
    expect(result.current.participantStarters).toEqual(['Say hello', 'Tell me a fact', 'Give me a tip', 'Summarise yourself']);
  });

  it('shows no greeting for a plain-model chat', () => {
    const { result } = renderHook(() =>
      useChatBoxParticipant({
        activeParticipant: undefined,
        conversationParticipants: [],
        target: { participant: undefined, participantId: undefined },
        isAgentsPage: false,
      }),
    );
    expect(result.current.welcomeMessage).toBeUndefined();
    expect(result.current.participantStarters).toBeUndefined();
  });

  it('keeps reading the editor participant on the agent editor surface', () => {
    const { result } = renderHook(() =>
      useChatBoxParticipant({
        activeParticipant: agent,
        conversationParticipants: [agent],
        target: { participant: agent, participantId: 41 },
        isAgentsPage: true,
      }),
    );
    expect(result.current.welcomeMessage).toBe('Hi from the greeter');
  });
});
