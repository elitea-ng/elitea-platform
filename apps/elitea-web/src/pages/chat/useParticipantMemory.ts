/**
 * Who the person last talked to in a chat, kept in this browser
 * (`useLocalActiveParticipant`) under the chat's id.
 */
import { useLocalActiveParticipant } from '@/features/chat-participants';

export interface RememberedParticipant {
  readonly participantId?: string;
  readonly isExplicitModel?: boolean;
}

export function useParticipantMemory() {
  const { getLocalActiveParticipant, clearLocalActiveParticipant, setLocalActiveParticipant, setLocalModelSelected } = useLocalActiveParticipant();
  return {
    recall: getLocalActiveParticipant,
    forget: clearLocalActiveParticipant,
    remember: setLocalActiveParticipant,
    rememberModel: setLocalModelSelected,
  };
}
