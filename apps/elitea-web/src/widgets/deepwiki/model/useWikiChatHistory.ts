/**
 * The wiki chat's SERVER-SIDE history: the stored transcript, the session
 * list, and the three things a reader does with sessions (start a new one,
 * resume one, delete one).
 *
 * Split out of `WikiChatDrawer` (issue 3984) so the drawer stays under the
 * 400-line budget. The code moved unchanged; the drawer passes in what it
 * used to close over.
 */
import { useEffect, useRef, useState } from 'react';

import { useQuery } from '@tanstack/react-query';

import type { WikiChatController } from '@/features/wiki-chat';

import type { WikiChatTarget } from '../api/wikiChatApi';
import {
  deleteWikiConversation,
  listWikiConversations,
  loadWikiTranscript,
  type WikiConversationSummary,
} from '../api/wikiHistoryApi';
import { forgetLocalWikiMessages, type WikiConversationKey } from '../lib/chatStorage';

export interface WikiChatHistoryInput {
  readonly open: boolean;
  readonly target: WikiChatTarget;
  readonly conversationKey: WikiConversationKey;
  readonly chat: WikiChatController;
}

/** How many listings a just-answered new conversation is looked for in, and the step between them. */
const AFTER_TURN_ATTEMPTS = 5;
const AFTER_TURN_DELAY_MS = 1000;

export function useWikiChatHistory({ open, target, conversationKey, chat }: WikiChatHistoryInput) {
  /*
   * THE SERVER'S COPY OF THIS CONVERSATION.
   *
   * Fetched only while the drawer is OPEN — a wiki page renders the drawer
   * closed, and a transcript nobody is looking at is a request per page view
   * for nothing. `staleTime: Infinity` is the other half of that: the answer
   * to "what did we say" changes only when THIS drawer says something, and it
   * already knows when it did, so a refetch on focus would replace the live
   * transcript with the server's slightly older one.
   */
  const [historyEpoch, setHistoryEpoch] = useState(0);
  // A conversation resumed by id from past the listing's first page (an old
  // link, issue 3990): the listing will not return it, so it is kept here.
  const beyondListing = useRef<WikiConversationSummary | undefined>(undefined);
  const history = useQuery({
    queryKey: ['deepwiki', 'wiki-chat-history', target.projectId, target.toolkitId, historyEpoch],
    enabled: open,
    staleTime: Infinity,
    queryFn: async () => {
      const listed = await listWikiConversations(target.projectId, target.toolkitId);
      const { key, minted } = conversationKey.resolve();
      const older = beyondListing.current;
      const conversations =
        older !== undefined && older.chatKey === key && !listed.some((row) => row.id === older.id)
          ? [...listed, older]
          : listed;
      let current = conversations.find((conversation) => conversation.chatKey === key);

      /*
       * A BROWSER THAT HAS NEVER BEEN HERE ADOPTS THE USER'S LATEST
       * CONVERSATION, and that is the feature rather than a convenience: on a
       * second device the drawer mints a key of its own, so without this it
       * would find no match and open empty — history stored on the server that
       * only the browser that wrote it can see is history nobody moved.
       *
       * Only when the key was MINTED by this very call. A browser that already
       * had one has already answered the question, and adopting over it would
       * resurrect the conversation the user just cleared.
       */
      if (!current && minted) {
        const adopted = conversations.find((conversation) => conversation.chatKey !== undefined);
        if (adopted?.chatKey !== undefined) {
          conversationKey.adopt(adopted.chatKey);
          current = adopted;
        }
      }

      return {
        // Whether this toolkit has ANY stored conversation, which is what
        // decides the fate of the local one below.
        stored: conversations.length > 0,
        messages: current ? await loadWikiTranscript(target.projectId, current.id) : [],
        // The FULL list and the resolved current id, both added for #873's
        // session picker (`WikiChatSessions`) — the query already asked the
        // listing for the reasons above; a second fetch just to render it
        // would be the request this whole comment block exists to avoid.
        conversations,
        currentId: current?.id,
      };
    },
  });

  /*
   * Hand the loaded transcript to the controller, and retire the local one.
   *
   * ONCE PER LOAD, hence the ref: `hydrate` refuses a running turn, so a hook
   * that re-ran on every render would keep replacing a finished transcript
   * with the same one and lose nothing — but it would also undo a turn the
   * moment it settled. Keying the ref on the query's data identity is what
   * makes "a new load happened" the trigger rather than "a render happened".
   *
   * The local conversation is forgotten only when the server HAS one for this
   * toolkit. A user whose questions predate this feature keeps them on screen
   * until they ask something new, and then gets the server's copy instead —
   * nothing is deleted before it has been replaced.
   */
  const hydrated = useRef<unknown>(null);
  /*
   * How many listings have been asked for since a turn finished in a
   * conversation the server did not list yet (0: none pending). The server
   * files the question after the invoke has answered and the answer after the
   * terminal poll has (internal/providerhost/chathistory), so the listing
   * that follows an answer can lag it: no row yet, or a row without the
   * answer. Such a load must not replace the live transcript, which is
   * ahead of it (issue 3990: DWIKI-032 lost the answer on screen and never
   * learned the conversation's id). It is asked again, a little later, until
   * the row is there.
   */
  const afterTurn = useRef(0);
  useEffect(() => {
    if (!history.data || hydrated.current === history.data) return undefined;
    hydrated.current = history.data;
    if (afterTurn.current > 0) {
      if (history.data.currentId !== undefined || afterTurn.current >= AFTER_TURN_ATTEMPTS) {
        afterTurn.current = 0;
        return undefined;
      }
      const attempt = afterTurn.current;
      afterTurn.current += 1;
      const timer = setTimeout(() => {
        setHistoryEpoch((epoch) => epoch + 1);
      }, AFTER_TURN_DELAY_MS * attempt);
      return () => {
        clearTimeout(timer);
      };
    }
    if (history.data.stored) {
      chat.hydrate(history.data.messages);
      forgetLocalWikiMessages(target.projectId, target.toolkitId);
    }
    return undefined;
    // The controller is rebuilt every render; depending on it would re-run
    // this on every frame. The guard above is what makes it run once.
    // eslint-disable-next-line react-hooks/exhaustive-deps -- see above
  }, [history.data, target.projectId, target.toolkitId]);

  // Refresh the session list once a turn just finished IN A SESSION THE
  // SERVER DOESN'T KNOW ABOUT YET. `currentId` stays undefined for a
  // fresh/renewed key until its first question is answered, and the
  // listing only refetches on `historyEpoch` bumps — without this, a
  // SECOND question right after Clear left the sessions dropdown showing
  // only the first session (DWIKI-019, #882 CI).
  //
  // Keyed on the isLoading FALLING EDGE, not on "messages exist": a browser
  // showing a pre-existing LOCAL conversation (never sent through this
  // session, `isLoading` never even turns true) has messages too, and
  // bumping for those wastes a request the "keeps a local conversation on
  // screen while the server has none" case does not expect.
  const wasLoading = useRef(chat.state.isLoading);
  useEffect(() => {
    const finished = wasLoading.current && !chat.state.isLoading;
    wasLoading.current = chat.state.isLoading;
    if (!finished || history.data?.currentId !== undefined) return;
    afterTurn.current = 1;
    setHistoryEpoch((epoch) => epoch + 1);
  }, [chat.state.isLoading, history.data?.currentId]);

  /*
   * "Clear" starts a NEW conversation; it does not erase the old one.
   *
   * That is the change server-side history forces, and it is the better
   * behaviour: the previous conversation stays stored and readable, and the
   * next question opens a fresh one rather than appending to a chat the user
   * has visibly finished with.
   */
  const startNewConversation = () => {
    conversationKey.renew();
    hydrated.current = null;
    afterTurn.current = 0;
    forgetLocalWikiMessages(target.projectId, target.toolkitId);
    chat.clear();
    // A new epoch, not a new key in the query key: the reload must re-ask the
    // listing (the conversation just left behind is now one of its rows) and
    // must do it exactly once.
    setHistoryEpoch((epoch) => epoch + 1);
  };

  /**
   * Switch to a PAST session (#873).
   *
   * Adopting the session's own key is the whole mechanism — it is exactly
   * how a second browser resumes the user's latest conversation above, aimed
   * instead at a session the reader picked. Refused with no key: a
   * conversation this listing returned without one cannot be filed into,
   * because there is nothing to send as `X-Elitea-Wiki-Chat`.
   */
  // Not `useCallback`: `startNewConversation` above it is the same plain
  // function every render already, and closing over it here rather than
  // memoizing against a stale copy is what keeps this handler from adopting
  // yesterday's `conversationKey`/`chat` the way a memoized closure would
  // (the zustand-blocker-closure-staleness shape this codebase has shipped
  // before).
  const resumeConversation = (conversation: WikiConversationSummary) => {
    if (conversation.chatKey === undefined) return;
    conversationKey.adopt(conversation.chatKey);
    beyondListing.current = conversation;
    hydrated.current = null;
    afterTurn.current = 0;
    chat.clear();
    setHistoryEpoch((epoch) => epoch + 1);
  };

  /**
   * Delete a stored session (#873).
   *
   * When the deleted row is the one on screen, this also starts a fresh
   * conversation — the alternative is a drawer left showing a transcript for
   * a conversation that no longer exists, which the next question would then
   * try to resume into a 404.
   */
  const deleteConversation = (conversation: WikiConversationSummary) => {
    void deleteWikiConversation(target.projectId, conversation.id).then(() => {
      if (conversation.id === history.data?.currentId) {
        startNewConversation();
      } else {
        setHistoryEpoch((epoch) => epoch + 1);
      }
    });
  };

  return {
    /** The listing for the current key has loaded (the full-height page waits for it, issue 3990). */
    loaded: history.isSuccess,
    conversations: history.data?.conversations ?? [],
    currentId: history.data?.currentId,
    startNewConversation,
    resumeConversation,
    deleteConversation,
  };
}
