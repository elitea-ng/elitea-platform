/**
 * Who the person last talked to in a chat, kept in this browser
 * (`useLocalActiveParticipant`). It is written under the id in the address,
 * the chat's GUID. What an earlier version wrote under the chat's number is
 * still read once the chat is loaded and its number is known (issue 4458).
 */
import { useCallback } from 'react';

import { useLocalActiveParticipant } from '@/features/chat-participants';

interface RememberedParticipant {
  readonly conversationId?: string;
  readonly participantId?: string;
  readonly isExplicitModel?: boolean;
}

export function useParticipantMemory() {
  const { getLocalActiveParticipant, clearLocalActiveParticipant, setLocalActiveParticipant, setLocalModelSelected } = useLocalActiveParticipant();

  const recall = useCallback(
    (conversationId: string | undefined, conversationNumber: string | undefined): RememberedParticipant => {
      if (!conversationId) return {};
      const own: RememberedParticipant = getLocalActiveParticipant(conversationId);
      if (own.conversationId || conversationNumber === undefined) return own;
      return getLocalActiveParticipant(conversationNumber);
    },
    [getLocalActiveParticipant],
  );

  const forget = useCallback(
    (conversationId: string, conversationNumber: string | undefined): void => {
      clearLocalActiveParticipant(conversationId);
      if (conversationNumber !== undefined) clearLocalActiveParticipant(conversationNumber);
    },
    [clearLocalActiveParticipant],
  );

  return { recall, forget, remember: setLocalActiveParticipant, rememberModel: setLocalModelSelected };
}
