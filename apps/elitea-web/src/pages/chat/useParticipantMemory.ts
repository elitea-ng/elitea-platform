/**
 * Who the person last talked to in a chat, kept in this browser
 * (`useLocalActiveParticipant`) under the id in the address, the chat's GUID.
 *
 * An earlier version kept it under the chat's number. The first time such a
 * chat is loaded, which is when its number is known, the entry moves to the
 * GUID (issue 4458). A choice already kept under the GUID is newer and wins.
 */
import { useEffect } from 'react';

import { useLocalActiveParticipant } from '@/features/chat-participants';

export interface RememberedParticipant {
  readonly participantId?: string;
  readonly isExplicitModel?: boolean;
}

interface LoadedChat {
  readonly id?: string | number | undefined;
  readonly uuid?: string | undefined;
}

/** The number of the chat in the address; `undefined` while another chat, or none, is loaded. */
function numberOf(conversationId: string | undefined, loaded: LoadedChat | undefined): string | undefined {
  if (conversationId === undefined || loaded?.id === undefined) return undefined;
  if (loaded.uuid?.toLowerCase() !== conversationId.toLowerCase()) return undefined;
  return String(loaded.id);
}

/** Call it above the effect that recalls the participant: the move runs first, in the same commit. */
export function useParticipantMemory(conversationId: string | undefined, loaded: LoadedChat | undefined) {
  const { getLocalActiveParticipant, moveLocalActiveParticipant, clearLocalActiveParticipant, setLocalActiveParticipant, setLocalModelSelected } =
    useLocalActiveParticipant();
  const conversationNumber = numberOf(conversationId, loaded);

  useEffect(() => {
    if (conversationId !== undefined && conversationNumber !== undefined) moveLocalActiveParticipant(conversationNumber, conversationId);
  }, [conversationId, conversationNumber, moveLocalActiveParticipant]);

  return {
    recall: getLocalActiveParticipant,
    forget: clearLocalActiveParticipant,
    remember: setLocalActiveParticipant,
    rememberModel: setLocalModelSelected,
  };
}
