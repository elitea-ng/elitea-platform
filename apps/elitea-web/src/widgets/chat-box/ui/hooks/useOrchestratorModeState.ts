/** The composer's orchestrator-mode toggle: on in each new conversation, then the person's choice for it (issue 4089); none on the agents page. */
import { useCallback } from 'react';

import { useConversationChoice, type ConversationKey } from './useConversationChoice';

/** The choices of the conversations seen in this page load. */
const kept = new Map<string, boolean>();
const on = (): boolean => true;

export function useOrchestratorModeState(conversation: ConversationKey, isAgentsPage: boolean | undefined) {
  const [enabled, setEnabled] = useConversationChoice(kept, conversation, on);
  const onToggle = useCallback(() => setEnabled(!enabled), [enabled, setEnabled]);
  return isAgentsPage ? { enabled: undefined, binding: undefined } : { enabled, binding: { enabled, onToggle } };
}
