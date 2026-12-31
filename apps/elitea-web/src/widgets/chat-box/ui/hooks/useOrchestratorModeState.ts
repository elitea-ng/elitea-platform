/** The composer's orchestrator-mode toggle: on in each new conversation, then the person's choice for it (issue 4089); none on the agents page, and none where the server says Auto-discovery is unavailable. */
import { useCallback } from 'react';

import { isChatDiscoveryAvailable, useRuntimeCapabilities } from '@/shared/api/runtimeCapabilities';
import type { ProjectId } from '@elitea/client-core/ids';

import { createConversationChoiceStore } from './conversationChoiceStore';
import { useConversationChoice, type ConversationKey } from './useConversationChoice';

const kept = createConversationChoiceStore<boolean>({
  storageKey: 'chat.orchestrator',
  parse: (raw) => (typeof raw === 'boolean' ? raw : null),
});
const on = (): boolean => true;

export function useOrchestratorModeState(conversation: ConversationKey, isAgentsPage: boolean | undefined, projectId?: ProjectId) {
  const [enabled, setEnabled] = useConversationChoice(kept, conversation, on);
  const onToggle = useCallback(() => setEnabled(!enabled), [enabled, setEnabled]);
  const available = isChatDiscoveryAvailable(useRuntimeCapabilities(projectId));
  if (isAgentsPage) return { enabled: undefined, binding: undefined };
  // The server says it is off (the installation, the project, or nothing to find): no badge, and a plain model chat. The person's saved choice is kept for when it is back.
  if (!available) return { enabled: false, binding: undefined };
  return { enabled, binding: { enabled, onToggle } };
}
