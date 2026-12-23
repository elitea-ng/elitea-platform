/** The composer's orchestrator-mode toggle: on in each new conversation, then the person's choice for it (issue 4089); none on the agents page. */
import { useCallback } from 'react';

import { createConversationChoiceStore } from './conversationChoiceStore';
import { useConversationChoice, type ConversationKey } from './useConversationChoice';

const kept = createConversationChoiceStore<boolean>({
  storageKey: 'chat.orchestrator',
  parse: (raw) => (typeof raw === 'boolean' ? raw : null),
});
const on = (): boolean => true;

export function useOrchestratorModeState(conversation: ConversationKey, isAgentsPage: boolean | undefined) {
  const [enabled, setEnabled] = useConversationChoice(kept, conversation, on);
  const onToggle = useCallback(() => setEnabled(!enabled), [enabled, setEnabled]);
  return isAgentsPage ? { enabled: undefined, binding: undefined } : { enabled, binding: { enabled, onToggle } };
}
