/**
 * Import a chat from the file of the chat export (`importConversation`). The
 * server reads only the title and the role, text and time of each message and
 * writes the new private chat in one transaction; the answer is its list row.
 * The hook refreshes the conversation lists, as a fork does, so the new chat
 * shows, and hands the row back so the caller opens it.
 */
import { useMutation, useQueryClient } from '@tanstack/react-query';

import { getListConversationsQueryKey, importConversation } from '@/shared/api/generated/chat/chat';
import type { ConversationSummary } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

const FOLDER_LIST_KEY = ['folder', 'list'] as const;

export function useImportConversation(projectId: string | undefined) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (file: File) => {
      if (projectId === undefined) throw new Error('Import needs a project');
      return unwrapBody(await importConversation(projectId, { file })) as ConversationSummary;
    },
    onSuccess: () => {
      if (projectId === undefined) return;
      void queryClient.invalidateQueries({ queryKey: getListConversationsQueryKey(projectId).slice(0, 1) });
      void queryClient.invalidateQueries({ queryKey: FOLDER_LIST_KEY });
    },
  });
}
