/**
 * The full-height chat's conversation in the URL (issue 3990):
 * `/deepwiki/$toolkitId/ask?conversation=<id>`.
 *
 * TWO DIRECTIONS, AND THE URL WINS WHEN IT MOVES. A conversation id that
 * arrives in the URL — a shared link, a reload, Back, a click in the session
 * list — is resumed: its chat key is adopted and its transcript loaded. Until
 * the listing has it on screen, nothing writes the URL back, or the
 * conversation the browser happened to hold would overwrite the one asked
 * for. Otherwise the URL follows the conversation on screen, REPLACING the
 * entry: a new conversation gets its id once its first answer is saved, and
 * that is not a step Back should stop at.
 *
 * The id is the stored conversation's, never its chat key: the key is what
 * files a question into a conversation, and a URL is something people share.
 * An id the listing's first page does not have (an older conversation) is
 * looked up by id; one the server will not show the caller, or of another
 * toolkit, is ignored, and the page shows what the browser holds.
 */
import { useEffect, useRef } from 'react';

import type { WikiConversationSummary } from '../api/wikiHistoryApi';

export interface ConversationUrlHistory {
  readonly loaded: boolean;
  readonly conversations: readonly WikiConversationSummary[];
  readonly currentId: string | undefined;
  readonly resumeConversation: (conversation: WikiConversationSummary) => void;
}

export function useConversationUrl(
  urlId: string | undefined,
  onUrlChange: (id: string | undefined) => void,
  history: ConversationUrlHistory,
  lookup: (id: string) => Promise<WikiConversationSummary | undefined>,
): void {
  const seen = useRef<string | undefined>(undefined);
  const pending = useRef<string | undefined>(undefined);
  const resumed = useRef<string | undefined>(undefined);
  const { loaded, conversations, currentId, resumeConversation } = history;

  useEffect(() => {
    if (urlId !== seen.current) {
      seen.current = urlId;
      pending.current = urlId;
    }
    const wanted = pending.current;
    if (wanted !== undefined) {
      if (currentId === wanted) {
        pending.current = undefined;
        resumed.current = undefined;
        return;
      }
      if (!loaded || resumed.current === wanted) return;
      // Once per id: the reload that follows clears `loaded` until it lands.
      resumed.current = wanted;
      const listed = conversations.find((conversation) => conversation.id === wanted);
      if (listed?.chatKey !== undefined) {
        resumeConversation(listed);
        return;
      }
      void lookup(wanted).then((found) => {
        if (pending.current !== wanted) return;
        if (found?.chatKey === undefined) {
          pending.current = undefined;
          resumed.current = undefined;
          return;
        }
        resumeConversation(found);
      });
      return;
    }
    if (loaded && currentId !== urlId) {
      seen.current = currentId;
      onUrlChange(currentId);
    }
  }, [urlId, loaded, conversations, currentId, resumeConversation, onUrlChange, lookup]);
}
