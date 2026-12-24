/**
 * The agent context meter slot (ADR-0050 decision 9b2, issue 1610): which
 * rows get one and which conversation it reads. See
 * `ParticipantsProps.renderAgentContext`.
 */
import type { ReactNode } from 'react';
import { useMemo } from 'react';

import { ChatParticipantType } from '../model/constants';
import type { TransformedParticipant } from '../model/types';
import type { ChatId } from '@elitea/client-core/ids';

/** The page's meter: the conversation the budget may query and the agent. */
export type AgentContextRenderer = (props: { conversationId: ChatId; participantId: number }) => ReactNode;

/** The chat participant row id of an agent row, for its meter; undefined for every other row. */
export function agentParticipantId(participant: TransformedParticipant): number | undefined {
  if (participant.entity_name !== ChatParticipantType.Applications) return undefined;
  const id = (participant as unknown as { id?: unknown }).id;
  return typeof id === 'number' && Number.isSafeInteger(id) && id > 0 ? id : undefined;
}

/** The meter for one row, or nothing (not an agent, or no slot). */
export function agentContextOf(
  render: ((props: { participantId: number }) => ReactNode) | undefined,
  participant: TransformedParticipant,
): { contextSlot?: ReactNode } {
  const participantId = render ? agentParticipantId(participant) : undefined;
  return render && participantId !== undefined ? { contextSlot: render({ participantId }) } : {};
}

/** The lead badge and menu for one agent row (ADR-0050 7d), or nothing. */
export function agentLeadOf(
  render: ((props: { participantId: number }) => ReactNode) | undefined,
  participant: TransformedParticipant,
): { leadSlot?: ReactNode } {
  const participantId = render ? agentParticipantId(participant) : undefined;
  return render && participantId !== undefined ? { leadSlot: render({ participantId }) } : {};
}

/** The avatar of one agent row (#3131), or nothing (the row keeps its own). */
export function agentAvatarOf(
  render: ((props: { participantId: number }) => ReactNode) | undefined,
  participant: TransformedParticipant,
): { avatarSlot?: ReactNode } {
  const participantId = render ? agentParticipantId(participant) : undefined;
  const avatar = render && participantId !== undefined ? render({ participantId }) : null;
  return avatar === null || avatar === undefined ? {} : { avatarSlot: avatar };
}

/** An agent row's lead badge and menu (1612) and its avatar (3131), each bound to the conversation; absent ones left out. */
export function useAgentRowSlots(
  lead: AgentContextRenderer | undefined,
  avatar: AgentContextRenderer | undefined,
  conversationId: ChatId | undefined,
): { renderAgentLead?: (props: { participantId: number }) => ReactNode; renderAgentAvatar?: (props: { participantId: number }) => ReactNode } {
  const renderAgentLead = useAgentContextSlot(lead, conversationId).renderAgentContext;
  const renderAgentAvatar = useAgentContextSlot(avatar, conversationId).renderAgentContext;
  return useMemo(() => ({ ...(renderAgentLead ? { renderAgentLead } : {}), ...(renderAgentAvatar ? { renderAgentAvatar } : {}) }), [renderAgentLead, renderAgentAvatar]);
}

/** Binds the meter to the conversation the budget may query (none for a new or replayed one). */
export function useAgentContextSlot(
  render: AgentContextRenderer | undefined,
  conversationId: ChatId | undefined,
): { renderAgentContext?: (props: { participantId: number }) => ReactNode } {
  return useMemo(
    () => (render && conversationId !== undefined
      ? { renderAgentContext: ({ participantId }: { participantId: number }) => render({ conversationId, participantId }) }
      : {}),
    [render, conversationId],
  );
}
