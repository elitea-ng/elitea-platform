import { chatPath, type AddressedChat } from '@/shared/lib/chatAddress';
import { SearchParams } from '@/shared/lib/params';
import { appPageLink } from '@/shared/lib/projectLink';
import type { ProjectId } from '@elitea/client-core/ids';

/** The deployment's link to a conversation in its project (Copy Link); `null` without a conversation or a configured deployment. */
export function conversationLink(chat: AddressedChat, projectId: ProjectId | null | undefined): string | null {
  if (chat === '') return null;
  return appPageLink(chatPath(projectId, chat));
}

/**
 * The link Copy Link gives in the chat list: the chat route opens it in that
 * project for any member (`shared_chat`).
 */
export function conversationShareLink(conversation: { readonly id: string; readonly uuid?: string | undefined; readonly name: string }, projectId: string | undefined): string | null {
  const link = conversationLink(conversation, projectId);
  if (link === null || projectId === undefined) return link;
  return `${link}?${new URLSearchParams({ [SearchParams.Name]: conversation.name, [SearchParams.SharedChat]: '1' }).toString()}`;
}

/** Copy text to the system clipboard; a refusal is not an error worth showing. */
export function copyText(text: string): void {
  void navigator.clipboard?.writeText(text).catch(() => undefined);
}
