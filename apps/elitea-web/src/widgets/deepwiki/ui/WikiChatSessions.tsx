/**
 * The wiki chat's past sessions — list, resume, delete (#873).
 *
 * WHAT THIS ADDS. Server-side history already let a browser CONTINUE its own
 * conversation across a reload; what it could not do is show the reader that
 * OTHER conversations exist for this toolkit, let them switch to one, or
 * remove one. This is that surface: a list of the toolkit's stored wiki
 * conversations (from `listWikiConversations`, already fetched by the
 * drawer's history query — this component renders the array, it does not
 * fetch a second one), the current session marked, and a delete action per
 * row.
 *
 * RESUME IS "ADOPT THE KEY". Which conversation a question is filed under is
 * decided entirely by `X-Elitea-Wiki-Chat` — the opaque key
 * `WikiConversationKey` holds — so resuming a past session means adopting
 * ITS key (`conversation.chatKey`) and re-hydrating the transcript, exactly
 * the mechanism the drawer already uses to adopt a conversation on a second
 * device. A session with no key cannot be resumed — every deepwiki-recorded
 * conversation has one, so an entry without it is a data anomaly rather than
 * the ordinary case, and Resume is disabled on it rather than sent to a key
 * that would file the next question in the wrong place.
 *
 * The menu itself is `shared/ui/ChatSessionsMenu` since issue 3973.
 *
 * DELETE GOES THROUGH THE ORDINARY CONVERSATION ROUTE. No new authorization
 * rule: `deleteWikiConversation` is the exact same `DELETE
 * /conversation/prompt_lib/{projectId}/{id}` the chat page's own
 * conversation list calls. Confirmed with `DeleteEntityModal`, the app's
 * standing delete-confirmation surface — a wiki transcript is exactly the
 * kind of thing "click and it's gone" should not apply to.
 */
import { memo, useMemo } from 'react';

import { t } from '@/shared/i18n';
import { ChatSessionsMenu, type ChatSessionSummary } from '@/shared/ui/ChatSessionsMenu';

import type { WikiConversationSummary } from '../api/wikiHistoryApi';

export interface WikiChatSessionsProps {
  /** This toolkit's stored wiki conversations, newest first. */
  readonly conversations: readonly WikiConversationSummary[];
  /** The conversation id the drawer currently has open, if any is loaded. */
  readonly currentConversationId: string | undefined;
  readonly onResume: (conversation: WikiConversationSummary) => void;
  readonly onDelete: (conversation: WikiConversationSummary) => void;
  readonly disabled: boolean;
}

type WikiSession = WikiConversationSummary & ChatSessionSummary;

/**
 * The drawer's sessions, through the shared `ChatSessionsMenu` (lifted from
 * here for the Inventory Ask panel, issue 3973). What is DeepWiki's is the
 * resume rule — a session with no key cannot be filed into — and the labels.
 */
export const WikiChatSessions = memo(function WikiChatSessions({
  conversations,
  currentConversationId,
  onResume,
  onDelete,
  disabled,
}: WikiChatSessionsProps) {
  const sessions = useMemo<readonly WikiSession[]>(
    () => conversations.map((conversation) => ({ ...conversation, resumable: conversation.chatKey !== undefined })),
    [conversations],
  );
  return (
    <ChatSessionsMenu<WikiSession>
      conversations={sessions}
      currentConversationId={currentConversationId}
      onResume={onResume}
      onDelete={onDelete}
      disabled={disabled}
      testIdPrefix="wiki-chat"
      labels={{
        open: t('widgets.deepwiki.chat.sessions', 'Past conversations'),
        remove: t('widgets.deepwiki.chat.deleteSession', 'Delete this conversation'),
        removeTitle: t('widgets.deepwiki.chat.deleteSessionTitle', 'Delete conversation'),
      }}
    />
  );
});
