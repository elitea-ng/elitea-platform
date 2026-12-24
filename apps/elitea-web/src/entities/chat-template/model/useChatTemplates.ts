/**
 * A project's chat templates (issue 4237): up to five named sets of participants, one of which can be the default a
 * new chat starts with. The server holds the list and the bounds (five templates, one default, twenty participants);
 * a client only asks, and says the server's refusal in the person's words.
 *
 * Participants are stored as ids. The names come from the read, so a rename shows at once and a deleted participant is
 * not listed.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { createChatTemplate, deleteChatTemplate, listChatTemplates, updateChatTemplate } from '@/shared/api/generated/chat/chat';
import type { ChatTemplate, ChatTemplateWrite } from '@/shared/api/generated/model';
import { unwrapListPage } from '@/shared/api/unwrap';

/** How many templates a project may hold. The server refuses a sixth with `chat_template_limit`. */
export const CHAT_TEMPLATE_LIMIT = 5;

const chatTemplateKeys = {
  list: (projectId: string) => ['chat-templates', projectId] as const,
};

async function readChatTemplates(projectId: string): Promise<readonly ChatTemplate[]> {
  return unwrapListPage<ChatTemplate>(await listChatTemplates(projectId), 'chatTemplates').rows;
}

/**
 * The project's templates. `enabled` false reads nothing (a new chat reads them only when it asks); `fresh` reads
 * them again whatever the cache holds (a new chat must not start from a default someone has since changed).
 */
export function useChatTemplates(projectId: string | undefined, enabled = true, fresh = false) {
  return useQuery({
    queryKey: chatTemplateKeys.list(projectId ?? ''),
    queryFn: () => readChatTemplates(projectId ?? ''),
    enabled: enabled && projectId !== undefined,
    ...(fresh ? { staleTime: 0, refetchOnMount: 'always' as const } : {}),
  });
}

/** Create, replace and delete; each refreshes the list. A refusal rejects with the server's code in its failure body. */
export function useChatTemplateMutations(projectId: string | undefined) {
  const queryClient = useQueryClient();
  const refresh = (): Promise<void> => queryClient.invalidateQueries({ queryKey: chatTemplateKeys.list(projectId ?? '') });
  return {
    create: useMutation({
      mutationFn: (body: ChatTemplateWrite) => createChatTemplate(projectId ?? '', body),
      onSuccess: refresh,
    }),
    update: useMutation({
      mutationFn: ({ id, body }: { readonly id: number; readonly body: ChatTemplateWrite }) => updateChatTemplate(projectId ?? '', id, body),
      onSuccess: refresh,
    }),
    remove: useMutation({
      mutationFn: (id: number) => deleteChatTemplate(projectId ?? '', id),
      onSuccess: refresh,
    }),
  };
}
