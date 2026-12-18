/**
 * The wiki chat, headless (issue 3990): the conversation, the server-side
 * sessions, and what the next question carries. Both layouts — docked beside
 * the reader and the full-height `/deepwiki/$toolkitId/ask` page — render
 * this one controller, so they cannot disagree about the conversation.
 *
 * Split out of `WikiChatDrawer`, where it lived as the drawer's body; the
 * reasoning that came with it is kept beside each piece.
 *
 * IT OWNS NO CONVERSATION STATE of its own. Everything rendered is derived
 * from `useWikiChat`. A second copy — a `messages` mirror, a cached
 * `isLoading` — is how a panel and a stream come to disagree about whether a
 * turn is still running.
 */
import { useCallback, useEffect, useMemo, useState } from 'react';

import { isThinkingBlock, useWikiChat, type ChatCapability } from '@/features/wiki-chat';

import { cancelWikiChat, pollWikiChat, startWikiChat, type WikiChatTarget } from '../api/wikiChatApi';
import { createWikiChatStorage, createWikiConversationKey, readLocalWikiMessages } from '../lib/chatStorage';
import type { WikiFileAttachment } from '../ui/WikiFileAttach';
import { scopedAttachments, type WikiChatScope } from './chatScope';
import { useWikiChatHistory } from './useWikiChatHistory';

export interface WikiChatPanelInput {
  /** Whether the chat is on screen: the stored transcript loads only then. */
  readonly open: boolean;
  readonly target: WikiChatTarget;
  readonly scope: WikiChatScope;
  /** The model chosen for the next question; '' for the toolkit's own. */
  readonly llmModel: string;
  /** A fresh identifier. Injected so a test can make ids predictable. */
  readonly newId?: (() => string) | undefined;
}


/**
 * The tool a running turn was asked with. Carried on the pending turn rather
 * than recomputed from the mode: the mode can move while a turn is in flight,
 * and polling or stopping the wrong tool's path is a 404.
 */
function pendingTool(capability: ChatCapability | null): string {
  return capability === 'research' ? 'deep_research' : 'ask';
}
export function useWikiChatPanel({ open, target, scope, llmModel, newId }: WikiChatPanelInput) {
  /*
   * The attachments live HERE, not in the conversation state. They are a
   * property of the next question, not of a turn already sent, so
   * `regenerate` re-asks with whatever is attached NOW, which is what the
   * controls on screen say it will do.
   */
  const [contextPaths, setContextPaths] = useState<readonly string[]>([]);
  const [attachments, setAttachments] = useState<readonly WikiFileAttachment[]>([]);
  // Stable for the life of the panel, so the conversation key is minted once
  // and the controller's id generator does not change identity per render.
  const mintId = useMemo(() => newId ?? (() => crypto.randomUUID()), [newId]);
  const storage = useMemo(
    () => createWikiChatStorage(target.projectId, target.toolkitId),
    [target.projectId, target.toolkitId],
  );
  // The handle sent with every question so the server files the turn in the
  // right conversation. It reads and writes `localStorage` lazily: minting
  // must not re-render, and a panel never opened must never mint. Both
  // layouts read the same key, so switching between them keeps the session.
  const conversationKey = useMemo(
    () => createWikiConversationKey(target.projectId, target.toolkitId, mintId),
    // mintId is stable for the life of the panel — see above.
    // eslint-disable-next-line react-hooks/exhaustive-deps -- see above
    [target.projectId, target.toolkitId],
  );
  // The LEGACY local conversation, read once and replaced by the server's.
  const localMessages = useMemo(
    () => readLocalWikiMessages(target.projectId, target.toolkitId),
    [target.projectId, target.toolkitId],
  );

  // The scope, the attachments and the model are folded into the target, so
  // `features/wiki-chat` needs no knowledge of any of them. What the
  // transcript stores is the question the user typed.
  const asking = useMemo<WikiChatTarget>(
    () => ({ ...target, ...scopedAttachments(scope, contextPaths, attachments), llmModel }),
    [target, scope, contextPaths, attachments, llmModel],
  );

  const chat = useWikiChat({
    invoke: (input) => startWikiChat(asking, input, conversationKey.read()),
    initialMessages: localMessages,
    poll: (invocationId) => pollWikiChat(target, pendingTool(chat.state.pendingCapability), invocationId),
    cancel: (invocationId) => cancelWikiChat(target, pendingTool(chat.state.pendingCapability), invocationId),
    storage,
    newId: mintId,
    // The answer as it is written (#3975), on the project event stream.
    streamProjectId: target.projectId,
  });

  // Opening restores the capability the LAST ANSWER was produced with.
  useEffect(() => {
    if (open) chat.restoreCapability();
    // Only on the open transition: depending on the controller would fight
    // the user's own toggle.
    // eslint-disable-next-line react-hooks/exhaustive-deps -- see above
  }, [open]);

  const history = useWikiChatHistory({ open, target, conversationKey, chat });

  const canRegenerate = useMemo(
    () => chat.state.messages.some((message) => !isThinkingBlock(message) && message.role === 'user'),
    [chat.state.messages],
  );

  const onContextPathsChange = useCallback((selected: readonly string[]) => {
    setContextPaths(selected);
  }, []);
  const onAttachmentsChange = useCallback((next: readonly WikiFileAttachment[]) => {
    setAttachments(next);
  }, []);

  return {
    /** The toolkit asked: a cited wiki page opens in it. */
    toolkitId: target.toolkitId,
    chat,
    history,
    canRegenerate,
    contextPaths,
    onContextPathsChange,
    attachments,
    onAttachmentsChange,
  };
}

export type WikiChatPanelController = ReturnType<typeof useWikiChatPanel>;
