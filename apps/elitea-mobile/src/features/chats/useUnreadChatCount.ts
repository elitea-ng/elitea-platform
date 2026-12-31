import { flattenConversationPages, useConversations } from '@/api/queries/conversations';
import { activityTitleBold, type ActivityRowFields } from '@/features/chats/activity';
import { useSession } from '@/state/session';

/** The chats holding an answer the user has not opened (the bold rows of the Chats list). */
export function countUnreadChats(rows: readonly ActivityRowFields[]): number {
  return rows.filter(activityTitleBold).length;
}

/** The Chats tab's badge text: nothing at zero, "99+" past 99. */
export function unreadBadgeText(count: number): string | undefined {
  if (count <= 0) return undefined;
  return count > 99 ? '99+' : String(count);
}

/**
 * How many chats of the selected project are unread, for the Chats tab's badge. Only the pages
 * the list has loaded are counted (the server has no total), which are the newest ones: where
 * an unread answer is. A server before client contract 1.12 sends no `unread` and the badge stays off.
 */
export function useUnreadChatCount(): number {
  const projectId = useSession((s) => s.projectId);
  const conversations = useConversations(projectId);
  return countUnreadChats(flattenConversationPages(conversations.data?.pages));
}
