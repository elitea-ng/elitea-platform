/**
 * Ported from `apps/elitea-ui/src/[fsd]/features/chat/ui/chat-box/
 * ChatMessageList.jsx` (302 lines) — renders the full message list for a
 * conversation, orchestrating individual message row rendering.
 *
 * Folds the baseline's `ChatMessageWrapper.jsx` (a per-message controller:
 * derive `isLastMessage`-gated callbacks, route to `UserMessage` vs
 * `ApplicationAnswer`) directly into this file's render loop rather than a
 * separate wrapper component — see `ChatMessageWrapper.tsx`'s deletion note
 * and this feature's `index.ts` barrel.
 *
 * Related props are grouped into option objects (`messageActions`/`tts`/
 * `continuation`/`pagination`) to stay under the §3.5 component-props
 * budget, mirroring the same grouping pattern used by sibling
 * `ApplicationAnswer.tsx`.
 */
import type { ReactNode } from 'react';
import { useCallback, useEffect, useMemo, useRef } from 'react';

import Box from '@mui/material/Box';
import Skeleton from '@mui/material/Skeleton';

import { ApplicationAnswer } from './ApplicationAnswer';
import { SteeringMessages } from './SteeringMessages';
import { foldTranscript, renderFolded } from './SideTalk';
import { UserMessage } from './UserMessage';
import { useStickToBottom } from './useStickToBottom';

import { STEERING_ERROR } from '@elitea/client-core/stream';
import { newSteeringKey, queueSteering } from '@/entities/conversation/api/steeringApi';
import { useChatSessionStore } from '@/entities/conversation';
import { useAgentAvatarMotion } from '../../model/agentAvatar.store';
import { useChatSteeringStore } from '../../model/chatSteering.store';
import { newestAnswerByParticipant } from './answerAvatars';
import { captionedForReader, isOtherAuthor, isOwnMessage } from './messageAuthorship';
import { WELCOME_MESSAGE_ID } from '@/shared/lib/enums';
import { ScrollableContainer } from '@/shared/ui/ScrollableContainer';
import type { SimpleBarInstance } from '@/shared/ui/ScrollableContainer';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { buildTranscriptRuns } from '../../lib/transcriptRuns';
import { TranscriptProjectProviders } from '../../model/transcriptProjectProviders';
import { TranscriptWorkbenchShell } from './TranscriptWorkbenchShell';
import { t } from '@/shared/i18n';
import { CONVERSATION_COLUMN } from '@/shared/ui/conversation-column';

import type { ChatMessageListProps } from './ChatMessageList.types';

// `ChatMessageListProps` and the per-group prop interfaces it composes
// (`ChatMessageListActions`/`Canvas`/`Tts`/`Continuation`/`Pagination`) live
// in `./ChatMessageList.types` — split out purely to keep this file under
// the §3.5 file-length budget, same rationale as `ApplicationAnswer.types.ts`.
// `features/chat-messages/index.ts` imports `ChatMessageListCanvas`/
// `ChatMessageListProps` directly from `./ChatMessageList.types`, not
// through this re-export.
export type {
  ChatMessageListActions,
  ChatMessageListCanvas,
  ChatMessageListContinuation,
  ChatMessageListPagination,
  ChatMessageListProps,
  ChatMessageListTts,
} from './ChatMessageList.types';

/** How close to the top (px) a scroll position must be to fire `onScrollToTop` — baseline: `ChatMessageList.jsx`'s own `scrollTop <= 20`. */
const SCROLL_TOP_THRESHOLD = 20;

/** Baseline `ChatMessageWrapper.jsx`'s `canDeleteThisAIMessage` — whether `userId` authored the question this AI answer replies to. */
function canDeleteAiMessage(
  chatHistory: readonly ChatMessage[],
  message: ChatMessage,
  userId: string | undefined,
): boolean {
  const question = chatHistory.find((item) => item.id === message.questionId);
  return isOwnMessage(userId, question?.userId);
}

/**
 * `ChatMessageList` — renders the full message list for a conversation.
 * Each message is rendered according to its role (user / assistant), with
 * per-message callback gating (delete/regenerate/continue/HITL) folded in
 * from the baseline's `ChatMessageWrapper`.
 */
// eslint-disable-next-line eslint/complexity, eslint/max-lines-per-function -- per-message gating folded in from ChatMessageWrapper; oxlint's complexity+max-lines are already disabled repo-wide for this directory (.oxlintrc.json)
export function ChatMessageList({
  chatHistory,
  isStreaming = false,
  userId,
  projectId,
  messageActions: { onCopyToClipboard, onDeleteAnswer, onRegenerateAnswer, onSubmitEditedMessage, onForkFromMessage } = {},
  canvas: { onEdit: onEditCanvas, selected: selectedCodeBlockInfo, onCreateFromSelection: onCreateCanvasFromSelection, onOpenFile: onOpenFileInCanvas } = {},
  tts: { autoSpeak = false, onAutoSpeak, speakingMessageId, speakingSegments, spokenRange } = {},
  continuation: {
    onContinueMcpExecution,
    renderAuthModal,
    renderLedgerSignIn,
    onContinueTokenLimitExecution,
    onHitlResume,
    hideContinueButton = false,
    hideHitlActions = false,
    staticPause,
  } = {},
  pagination: { isLoadingMore = false, onScrollToTop } = {},
  emptyState,
  assistant: { name: assistantName, conversationUuid, readerName } = {},
  steering,
}: ChatMessageListProps): ReactNode {
  const steeringCfg = typeof steering === 'object' ? steering : undefined;
  const steeringEnabled = typeof steering === 'boolean' ? steering : Boolean(steeringCfg?.enabled);
  const { footer, centered = false, isPipeline: isPipelineTarget = false, isStopping = false, onStopRun } = steeringCfg ?? {};
  const scrollRef = useRef<SimpleBarInstance | null>(null);
  const listRef = useRef<HTMLUListElement | null>(null);
  const messageRowRefs = useRef<Record<string, HTMLElement | null>>({});

  const messageIdToView = useChatSessionStore((state) => state.messageIdToView);
  const setMessageIdToView = useChatSessionStore((state) => state.setMessageIdToView);

  const setMessageRowRef = useCallback(
    (id: string) => (el: HTMLElement | null) => {
      messageRowRefs.current[id] = el;
    },
    [],
  );

  // Baseline `getOnSubmit` gating (ChatMessageList.jsx): edit-and-resubmit is
  // only offered for the single last user-role message, owned by the current
  // user, while nothing is streaming. `isLoading` isn't in this component's
  // props yet (ChatBox.tsx doesn't supply it) so it's omitted here rather
  // than invented.
  // Steering (contract 1.27): an injected message that the transcript already holds is not shown two times.
  const transcriptIds = useMemo(() => new Set(chatHistory.map((message) => message.id)), [chatHistory]);
  // One avatar per list moves: the active participant's newest answer (ADR-0050 decision 6).
  const motionOf = useAgentAvatarMotion(conversationUuid);
  const newestAnswerIds = useMemo(() => newestAnswerByParticipant(chatHistory), [chatHistory]);
  const lastUserMessageIndex = useMemo(
    () => chatHistory.reduce((last, msg, i) => (msg.role === 'user' ? i : last), -1),
    [chatHistory],
  );
  const runs = useMemo(
    () => buildTranscriptRuns(chatHistory, { isPipelineConversation: isPipelineTarget, isStopping, assistantName }),
    [chatHistory, isPipelineTarget, isStopping, assistantName],
  );
  const handleSteerRun = useCallback(async (runId: string, text: string): Promise<void> => {
    if (!projectId) return;
    const targetRun = runs.find((run) => run.id === runId);
    if (!targetRun || !isStreaming || !targetRun.steerable || targetRun.isPipeline || targetRun.inPipelineSubtree) {
      throw new Error(t('features.chatMessages.steerTurnEnded', 'The active turn has already ended.'));
    }
    const store = useChatSteeringStore.getState();
    if (store.unsupported[targetRun.messageId]) {
      throw new Error(t('features.chatMessages.steerNotSupported', 'Live steering is not supported for this run.'));
    }
    const targetCallId = targetRun.tier > 0 ? targetRun.targetCallId : undefined;
    if (targetRun.tier > 0 && !targetCallId) throw new Error(t('features.chatMessages.steerNotSupported', 'Live steering is not supported for this run.'));
    const result = await queueSteering({ projectId, responseMessageId: targetRun.messageId }, text, newSteeringKey(), targetCallId);
    if (result.ok) {
      if (result.item) {
        if (!targetCallId && conversationUuid) store.addOwn(targetRun.messageId, { projectId: String(projectId), conversationKey: conversationUuid }, result.item.id);
        store.apply(targetRun.messageId, [result.item]);
      }
      return;
    }
    if (result.code === STEERING_ERROR.notSupported) {
      store.markUnsupported(targetRun.messageId);
      throw new Error(t('features.chatMessages.steerNotSupported', 'Live steering is not supported for this run.'));
    }
    if (result.code === STEERING_ERROR.turnNotRunning) {
      throw new Error(t('features.chatMessages.steerTurnEnded', 'The active turn has already ended.'));
    }
    if (result.code === STEERING_ERROR.rateLimited) {
      throw new Error(t('features.chatMessages.steerRateLimited', 'Too many steering messages at once. Please wait a moment and try again.'));
    }
    if (result.code === STEERING_ERROR.queueFull) {
      throw new Error(t('chatMessages.steering.queueFull', 'This turn has too many waiting messages. Your message is sent after the turn.'));
    }
    throw new Error(t('features.chatMessages.steerFailed', 'Failed to send steering message.'));
  }, [conversationUuid, isStreaming, projectId, runs]);

  // Land at the bottom on open/send and follow a streaming reply while the
  // reader stays at the bottom — see `useStickToBottom` for why the message
  // count alone (the baseline's `[activeConversation?.id]` effect) is not enough.
  useStickToBottom({
    scrollRef,
    contentRef: listRef,
    firstId: chatHistory[0]?.id,
    lastId: chatHistory.at(-1)?.id,
    count: chatHistory.length,
  });

  useEffect(() => {
    const scrollEl = scrollRef.current?.getScrollElement();
    if (!scrollEl || !onScrollToTop) return undefined;
    const handleScroll = (): void => {
      if (scrollEl.scrollTop <= SCROLL_TOP_THRESHOLD) onScrollToTop();
    };
    scrollEl.addEventListener('scroll', handleScroll);
    return () => scrollEl.removeEventListener('scroll', handleScroll);
  }, [onScrollToTop]);

  useEffect(() => {
    if (!messageIdToView || !chatHistory.length) return;
    const target = messageRowRefs.current[messageIdToView];
    if (target) {
      target.scrollIntoView({ behavior: 'smooth', block: 'center' });
      setMessageIdToView('');
    }
  }, [messageIdToView, chatHistory, setMessageIdToView]);

  const hasMessages = Boolean(chatHistory?.length);

  return (
    <TranscriptProjectProviders projectId={projectId}>
    <TranscriptWorkbenchShell
      runs={runs}
      onSteerRun={steeringEnabled && !hideHitlActions && projectId && isStreaming && !isPipelineTarget ? handleSteerRun : undefined}
      onStopRun={hideHitlActions ? undefined : onStopRun}
      isStopping={isStopping}
      hideHitlActions={hideHitlActions}
      onHitlResume={!hideHitlActions ? onHitlResume : undefined}
      staticPause={hideHitlActions ? undefined : staticPause}
      staticPauseMessageId={hideHitlActions ? undefined : staticPause?.pause.messageId}
      projectId={projectId}
      footer={footer}
      centered={centered && !hasMessages}
    >
    {!hasMessages ? (
      <Box
        sx={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          py: 4,
          color: 'text.secondary',
        }}
      >
        {emptyState ?? t('features.chatMessages.noMessages', 'No messages yet')}
      </Box>
    ) : (
    <ScrollableContainer ref={scrollRef}>
      {/*
        * A plain `<ul>`, NOT MUI's `<List>`: `shared/brand/mui-overrides/
        * MuiList.ts` styles the untagged `MuiList` variant as a MENU card
        * (`background.secondary` + a `border.lines` hairline + the default
        * shadow + `min-width: 12.5rem`), and that key is what `<List>`
        * reads — so the whole transcript rendered inside a floating
        * menu-shaped panel, which the production UI does not have. The
        * override's own doc claims "`<List>` is not used unwrapped anywhere
        * else in this app (grepped)"; this file was that use.
        *
        * Padding matches the baseline's `MessageList`
        * (`components/Chat/StyledComponents.jsx:108-114`:
        * `padding: 0 0.75rem 0.75rem`).
        */}
      <Box
        component="ul"
        ref={listRef}
        data-testid="chat-message-list"
        sx={{ ...CONVERSATION_COLUMN, flexGrow: 1, listStyle: 'none', marginY: 0, paddingTop: 2, paddingBottom: 1.5 }}
      >
        {isLoadingMore && (
          <Box component="li" sx={{ display: 'flex', flexDirection: 'column', gap: 1, pb: 1, listStyle: 'none' }}>
            {Array.from({ length: 3 }).map((_, index) => (
              // eslint-disable-next-line react/no-array-index-key -- fixed-length placeholder rows, no stable identity
              <Skeleton key={index} animation="wave" variant="rounded" sx={{ width: '100%', height: '3rem' }} />
            ))}
          </Box>
        )}
        {foldTranscript(chatHistory).map((entry) => renderFolded(entry, (message, index) => {
          const isUser = message.role === 'user';
          const messageId = message.id;
          const isLastMessage = index === chatHistory.length - 1;
          /*
           * `isLastMessage && isStreaming` is a FALLBACK for the few frames
           * between a turn's optimistic append and the reducer's first
           * `isStreaming` stamp on THIS message — a brand-new placeholder
           * with no answer in it yet. It must not outlive that window: the
           * page-level `isStreaming` this ORs in is itself an OR of three
           * sources (composer Stop, persisted-history catch-up, the live
           * transport — see `ChatBox.tsx`'s own comment on it), and none of
           * them is guaranteed to settle back to `false` the instant THIS
           * message's own turn ends — the persisted-history source in
           * particular is read off a conversation-messages fetch that a
           * finished turn does not itself invalidate. A last message that
           * already carries an answer (text, or a stored canvas item) is
           * proof the placeholder window is over, so its OWN state — not a
           * page-level flag with three unrelated reasons to be `true` — must
           * decide whether the reader can still act on it. Before this
           * guard, a stuck/late page-level flag permanently hid the "Create
           * canvas" selection control (and disabled regenerate) on the very
           * last message of a conversation that had visibly finished
           * answering.
           */
          const hasRenderedAnswer = Boolean(message.content) || (message.messageItems?.length ?? 0) > 0;
          const messageIsStreaming = Boolean(message.isStreaming) || (isLastMessage && isStreaming && !hasRenderedAnswer);
          // Ownership goes through `isOwnMessage` on every branch, so the
          // String-normalisation and the unstated-reader/unstated-author rules
          // are decided in exactly one place (see its docblock).
          const isEligibleForEdit =
            isUser && index === lastUserMessageIndex && !isStreaming && isOwnMessage(userId, message.userId);
          const canDeleteMessage = isUser
            ? isOwnMessage(userId, message.userId)
            : canDeleteAiMessage(chatHistory, message, userId);
          const handleDelete =
            isLastMessage && message.id !== WELCOME_MESSAGE_ID && !message.isSummarized && canDeleteMessage && onDeleteAnswer
              ? () => { onDeleteAnswer(messageId); }
              : undefined;
          const handleCopy = onCopyToClipboard ? () => { onCopyToClipboard(message); } : undefined;
          const handleCopyText = onCopyToClipboard ? () => { onCopyToClipboard(message, 'text'); } : undefined;
          // A fork point must be settled on the server: not streaming, not loading, not waiting for an approval, and stored (not the welcome row).
          const isSettled = !messageIsStreaming && !message.isLoading && !message.isRegenerating && message.hitlInterrupt === undefined && (message.hitlInterrupts?.length ?? 0) === 0 && message.staticPause === undefined;
          const handleFork = onForkFromMessage && isSettled && message.id !== WELCOME_MESSAGE_ID ? () => { onForkFromMessage(messageId); } : undefined;

          return (
            <Box
              component="li"
              key={messageId}
              data-testid="chat-message-item"
              ref={setMessageRowRef(messageId)}
              // The one gap between turns: the rows carry no padding of their own.
              sx={{ listStyle: 'none', width: '100%', mb: 2 }}
            >
              {isUser ? (
                <UserMessage
                  message={captionedForReader(message, userId, readerName)}
                  messageId={messageId}
                  isOwn={!isOtherAuthor(userId, message.userId)}
                  projectId={projectId}
                  onOpenFileInCanvas={onOpenFileInCanvas}
                  onCopy={handleCopy}
                  onDelete={handleDelete}
                  onFork={handleFork}
                  onSubmit={isEligibleForEdit ? onSubmitEditedMessage : undefined}
                />
              ) : (
                <ApplicationAnswer
                  answer={message}
                  messageId={messageId}
                  isLastMessage={isLastMessage}
                  // issue 974: the flag that lets this row's auto-read effect fire.
                  // It was declared on the `tts` prop group and destructured
                  // nowhere, so speaking mode reached the composer and never
                  // the answers — the mode's whole point (reading the reply
                  // back) could not happen.
                  isSpeakingMode={autoSpeak}
                  author={{
                    participantName: message.authorName ?? assistantName,
                    motion: motionOf({ participantId: message.authorParticipantId, newest: newestAnswerIds.has(message.id) }),
                  }}
                  toolActions={message.toolActions}
                  status={{ isLoading: Boolean(message.isLoading), isStreaming: messageIsStreaming }}
                  actions={{
                    onCopy: handleCopy,
                    onCopyText: handleCopyText,
                    onDelete: handleDelete,
                    onFork: handleFork,
                    onRegenerate:
                      isLastMessage && !message.isLoading && !messageIsStreaming && onRegenerateAnswer
                        ? () => { onRegenerateAnswer(messageId); }
                        : undefined,
                    shouldDisableRegenerate: messageIsStreaming || Boolean(message.isLoading) || message.id === WELCOME_MESSAGE_ID,
                    onEditCanvas, selectedCodeBlockInfo, onCreateCanvasFromSelection, onOpenFileInCanvas,
                  }}
                  continuation={{
                    hideContinueButton,
                    onContinueMcpExecution: isLastMessage ? onContinueMcpExecution : undefined,
                    renderAuthModal,
                    renderLedgerSignIn,
                    onContinueTokenLimitExecution: isLastMessage ? onContinueTokenLimitExecution : undefined,
                  }}
                  hitl={{
                    hitlInterrupt: hideHitlActions ? undefined : message.hitlInterrupt,
                    hitlInterrupts: hideHitlActions ? undefined : message.hitlInterrupts,
                    onHitlResume: !hideHitlActions && isLastMessage ? onHitlResume : undefined,
                    staticPause: !hideHitlActions && staticPause?.pause.messageId === messageId ? staticPause : undefined,
                    onStopRun: !hideHitlActions && isLastMessage ? onStopRun : undefined,
                    isStopping,
                  }}
                  tts={{
                    onAutoSpeak,
                    ...(speakingMessageId && { speakingMessageId }),
                    ...(speakingSegments && { speakingSegments }),
                    ...(spokenRange && { spokenRange }),
                  }}
                  feedback={{
                    projectId,
                    enabled: message.id !== WELCOME_MESSAGE_ID && !message.isSummarized,
                  }}
                />
              )}
              {!isUser && steeringEnabled && !isPipelineTarget && !message.isPipeline && (
                <SteeringMessages responseMessageId={messageId} transcriptIds={transcriptIds} isLive={messageIsStreaming || Boolean(message.isLoading)} />
              )}
            </Box>
          );
        }))}
      </Box>
    </ScrollableContainer>
    )}
    </TranscriptWorkbenchShell>
    </TranscriptProjectProviders>
  );
}
