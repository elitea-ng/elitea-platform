/**
 * The Ask panel's past sessions: list, resume, delete (issue 3973), the
 * DeepWiki drawer's pattern (`widgets/deepwiki/ui/WikiChatDrawer.tsx`) for a
 * chat that keeps its session key in memory.
 *
 * NO AUTO-ADOPT. The panel opens on a new conversation; earlier ones are a
 * click away in the list. The drawer adopts the latest because its key lives
 * in `localStorage` and must follow the user across devices; Ask's key lives
 * only as long as the panel, so "continue where I was" IS picking the session.
 *
 * The list is fetched only while the panel is open, and refetched when a
 * question settles (the conversation it opened or touched moves to the top)
 * and after a delete.
 */
import { useCallback, useEffect, useRef } from 'react';

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import type { InventoryTarget } from '@/entities/inventory';

import {
  deleteAskConversation,
  listAskConversations,
  loadAskTranscript,
  type AskConversationSummary,
} from '../api/askHistoryApi';
import type { InventoryAskController } from './useInventoryAsk';

/** What the sessions menu renders and drives. */
export interface AskSessionsController {
  readonly conversations: readonly AskConversationSummary[];
  /** The stored conversation on screen, when it has been saved yet. */
  readonly currentId: string | undefined;
  readonly resume: (conversation: AskConversationSummary) => void;
  readonly remove: (conversation: AskConversationSummary) => void;
  /** True while a question runs or a session loads: switching is refused. */
  readonly busy: boolean;
}

const sessionsKey = (target: InventoryTarget) =>
  ['inventory', 'ask-sessions', target.projectId, target.toolkitId] as const;

export function useAskSessions(
  target: InventoryTarget,
  ask: Pick<InventoryAskController, 'chatKey' | 'pendingQuestion' | 'resume' | 'clear'>,
  options: { readonly enabled: boolean },
): AskSessionsController {
  const queryClient = useQueryClient();
  const key = sessionsKey(target);
  const list = useQuery({
    queryKey: key,
    enabled: options.enabled,
    queryFn: () => listAskConversations(target.projectId, target.toolkitId),
  });
  const refresh = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: sessionsKey(target) });
  }, [queryClient, target]);

  // A question that just SETTLED was saved (or touched) a conversation.
  const wasRunning = useRef(ask.pendingQuestion !== null);
  useEffect(() => {
    const running = ask.pendingQuestion !== null;
    if (wasRunning.current && !running) refresh();
    wasRunning.current = running;
  }, [ask.pendingQuestion, refresh]);

  const { resume: adopt, clear } = ask;
  const loading = useMutation({
    mutationFn: async (conversation: AskConversationSummary) => ({
      chatKey: conversation.chatKey,
      turns: await loadAskTranscript(target.projectId, conversation.id),
    }),
    onSuccess: ({ chatKey, turns }) => {
      if (chatKey !== undefined) adopt(turns, chatKey);
    },
  });
  const removing = useMutation({
    mutationFn: (conversation: AskConversationSummary) =>
      deleteAskConversation(target.projectId, conversation.id),
    onSuccess: (_, conversation) => {
      // The session on screen no longer exists: the next question must not
      // try to append to it, so the panel starts a new one.
      if (conversation.chatKey === ask.chatKey) clear();
      refresh();
    },
  });

  const conversations = list.data ?? [];
  return {
    conversations,
    currentId: conversations.find((conversation) => conversation.chatKey === ask.chatKey)?.id,
    resume: loading.mutate,
    remove: removing.mutate,
    busy: ask.pendingQuestion !== null || loading.isPending,
  };
}
