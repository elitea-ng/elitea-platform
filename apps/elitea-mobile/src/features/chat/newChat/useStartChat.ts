import { useQueryClient } from '@tanstack/react-query';
import { router } from 'expo-router';
import { useRef } from 'react';

import { StartConversationError, startConversationWithAgent } from '@/api/queries/agents';
import { defaultSearchToolkit } from '@/api/queries/defaultSearch';
import { queryKeys } from '@/api/queries/keys';
import { NEW_CHAT_NAME, startConversationWithModel } from '@/api/queries/models';
import type { ObjectId } from '@/api/ids';
import type { Choice } from '@/features/chat/newChat/choice';
import { firstMessageName } from '@/features/chat/useAutoConversationName';
import { handOff, handOffFirstMessage, type ThenAction } from '@/features/intents/intentHandoff';

/** What the new conversation does once it is open. */
export type StartPlan =
  /** The user tapped Send: the text goes out once. */
  | { kind: 'send'; text: string }
  /** The user tapped Attach: the text waits in the composer and the picker opens. */
  | { kind: 'attach'; source: Extract<ThenAction, 'photos' | 'files'>; text: string };

const STARTING = 'Your chat is starting.';

function failureText(error: unknown): string {
  return error instanceof StartConversationError && error.reason === 'no_version' ? 'This agent has no published version yet.' : "Couldn't start the conversation. Try again.";
}

/**
 * Creates the conversation for `choice` and opens it, at most once per screen: the in-flight
 * guard is a ref (a state would change a render later, so a second tap in that window would make a
 * second conversation). Resolves to null once it has navigated, or to the sentence to show when
 * it failed (the guard is released then, so Send can try again).
 */
export function useStartChat(projectId: ObjectId | null): (choice: Choice, plan: StartPlan) => Promise<string | null> {
  const queryClient = useQueryClient();
  const busy = useRef(false);
  return async (choice, plan) => {
    if (projectId === null) return 'No project selected.';
    if (busy.current) return STARTING;
    busy.current = true;
    try {
      const created =
        choice.kind === 'agent'
          ? await startConversationWithAgent(projectId, choice.agent)
          : await startConversationWithModel(
              projectId,
              choice.model,
              await defaultSearchToolkit(queryClient, projectId),
              undefined,
              (plan.kind === 'send' ? firstMessageName(plan.text) : '') || NEW_CHAT_NAME,
            );
      void queryClient.invalidateQueries({ queryKey: queryKeys.conversations(projectId) });
      const intent =
        plan.kind === 'send'
          ? handOffFirstMessage(plan.text)
          : handOff({ agent: null, prefill: plan.text.trim() === '' ? null : plan.text, then: plan.source });
      // Stays set: the screen is being replaced, and a late second tap must not start another chat.
      router.replace({ pathname: '/c/[id]', params: { id: String(created.id), intent } });
      return null;
    } catch (error) {
      busy.current = false;
      return failureText(error);
    }
  };
}
