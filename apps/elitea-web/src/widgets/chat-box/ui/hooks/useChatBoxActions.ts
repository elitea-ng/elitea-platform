/**
 * Split out of `ChatBox.tsx` to stay under the file-length/component-props/
 * complexity budgets (§3.5) — the stable action-callback bundle ChatBox's
 * render passes down to `ChatMessageList`/`NewChatInput` (send, regenerate,
 * copy, delete, edit-and-resubmit, HITL resume, MCP/token-limit continue,
 * clear chat, conversation-starter send).
 */
import type { RefObject } from 'react';
import { useCallback, useRef } from 'react';

import { currentNodeRecoveryBinding } from '@/features/chat-messages';
import { t } from '@/shared/i18n';
import type { ChatMessage, useDeleteMessageAlert } from '@/features/chat-messages';

import { useCopyNotice, type CopyNotice } from './useCopyNotice';
import { useRefusedMessage } from './useRefusedMessage';
import { useStableRef } from './useStableRef';
import type { useChatBoxData } from './useChatBoxData';
import type { SendResult, useChatBoxHandlers } from './useChatBoxHandlers';
import type { useChatBoxState } from './useChatBoxState';

interface ChatInputHandleLike {
  reset?: () => void;
  setValue?: (value: string) => void;
  getInputContent?: () => string;
}

export interface UseChatBoxActionsParams {
  readonly chatInputRef: RefObject<ChatInputHandleLike | null>;
  readonly data: ReturnType<typeof useChatBoxData>;
  readonly state: ReturnType<typeof useChatBoxState>;
  readonly handlers: ReturnType<typeof useChatBoxHandlers>;
  readonly deleteAlert: ReturnType<typeof useDeleteMessageAlert>;
  readonly messages: readonly ChatMessage[];
  readonly isAgentsPage: boolean | undefined;
  readonly readAloudStop: () => void;
  readonly onConversationCreated?: ((conversation: { readonly id?: string | number; readonly uuid?: string }) => void) | undefined;
  /** Tells the user a message went out without the project skills it names, which could not be read. */
  readonly onSkillsUnavailable?: ((message: string) => void) | undefined;
  /** ADR-0050 7c: the `addressed_to` of the question (the agents its mentions address); clears the picks. */
  readonly takeAddressedTo?: ((question: string) => readonly number[]) | undefined;
  /** The conversation on screen: a refused message goes back only to the composer it was sent from. */
  readonly conversationUuid?: string | undefined;
}

export interface UseChatBoxActionsResult {
  readonly handleSend: (question: string) => void;
  readonly handleSendStarter: (starter: string) => void;
  readonly handleRegenerate: (messageId: string) => void;
  readonly handleCopy: (message: ChatMessage) => void;
  readonly copyNotice: CopyNotice;
  readonly handleDeleteAnswer: (messageId: string) => void;
  readonly handleSubmitEditedMessage: (messageId: string, updatedItems: readonly { uuid?: string | undefined; content: string; item_type: string }[]) => void;
  readonly handleHitlResume: (payload: { action: 'approve' | 'reject' | 'edit' | 'block_with_comment' | 'answer' | 'continue' | 'authorize' | 'skip'; value?: string | undefined; toolCallId?: string | undefined }) => void;
  readonly handleContinueMcpExecution: (messageId: string, addToIgnoreList?: boolean, authorizationRequestId?: string) => void;
  readonly handleContinueTokenLimit: (messageId: string) => void;
  readonly handleClear: () => void;
}

export function useChatBoxActions({
  chatInputRef,
  data,
  state,
  handlers,
  deleteAlert,
  messages,
  isAgentsPage,
  readAloudStop,
  onConversationCreated,
  onSkillsUnavailable,
  takeAddressedTo,
  conversationUuid,
}: UseChatBoxActionsParams): UseChatBoxActionsResult {
  const resolvingSkillsRef = useRef(false);
  const holdMessage = useRefusedMessage(chatInputRef, conversationUuid);
  const settleSend = useCallback((result: SendResult, giveBack: () => void) => {
    if (result.editMessage) giveBack();
    // Announced on `result.createdConversation` alone, NOT on `success`:
    // the row is committed before any transport is tried, so a turn that
    // then fails still leaves a conversation the route and the rail have
    // to learn about (see `SendResult`).
    if (result.createdConversation) onConversationCreated?.(result.createdConversation);
    // A message that went to people only, with run inputs no agent read: a small notice, not an error.
    if (result.notice !== undefined) onSkillsUnavailable?.(result.notice);
  }, [onConversationCreated, onSkillsUnavailable]);
  const sendResolved = useCallback(
    (question: string, projectSkillIds: readonly string[]) => {
      const isSendingToUser = state.isMentioningEveryone || state.selectedUsers.length > 0;
      // USER ids, not the participant ids the picker is keyed by. The start
      // route parses `user_ids` as `centry.notifications.user_id`; a
      // participant id there names a different person or nobody. A mention
      // whose participant carries no `entity_meta.id` is dropped rather than
      // sent as a participant id — the server would take it at face value.
      const userIds = (state.isMentioningEveryone
        ? state.users.filter((u) => u.id !== '@everyone')
        : state.selectedUsers
      )
        .map((u) => u.userId)
        .filter((id): id is string => typeof id === 'string' && id !== '');
      const isMentioningEveryone = state.isMentioningEveryone;
      const addressedTo = takeAddressedTo?.(question) ?? [];
      state.setIsMentioningEveryone(false);
      state.setSelectedUsers([]);
      state.slash.resetSlash();
      // issue 974: a new question ends the previous answer's read-out, exactly as
      // the reference SPA's `onSendMessage` does. Otherwise the old answer is
      // still being spoken while the new one streams in.
      readAloudStop();
      chatInputRef.current?.reset?.();
      const pendingAttachments = data.attachments.state.attachments;
      data.attachments.state.onClearAttachments();
      const giveBack = holdMessage(question, pendingAttachments, data.attachments.state.onAttachFiles);
      void handlers
        .sendQuestion({ question, attachments: pendingAttachments, isSendingToUser, userIds, isMentioningEveryone, projectSkillIds, addressedTo })
        .then((result) => { settleSend(result, giveBack); });
    },
    [data.attachments.state, handlers, state, chatInputRef, holdMessage, settleSend, readAloudStop, takeAddressedTo],
  );

  const handleSend = useCallback(
    (question: string) => {
      if (!question.trim() || data.hasPendingHitlInterrupt || currentNodeRecoveryBinding(messages) || state.isActiveParticipantBroken) return;
      // A `~Name` of one of the project's skills is sent by id, so the send
      // waits for the project's skills when they are not read yet. If they
      // cannot be read the message still goes (a skills outage must not lock
      // the composer), and the user is told the project skills were left out.
      const known = state.skill.projectSkillIdsFor(question);
      if (known !== null) {
        sendResolved(question, known);
        return;
      }
      if (resolvingSkillsRef.current) return;
      resolvingSkillsRef.current = true;
      state.skill.resolveProjectSkillIds(question).then(
        (ids) => { resolvingSkillsRef.current = false; sendResolved(question, ids); },
        () => {
          resolvingSkillsRef.current = false;
          onSkillsUnavailable?.(t('widgets.chatBox.projectSkillsUnavailable', 'The project skills could not be loaded, so the message was sent without them.'));
          sendResolved(question, []);
        },
      );
    },
    [data.hasPendingHitlInterrupt, messages, state, sendResolved, onSkillsUnavailable],
  );

  const handleSendStarter = useCallback(
    (starter: string) => {
      state.setHasStarterBeenSent(true);
      chatInputRef.current?.reset?.();
      chatInputRef.current?.setValue?.(starter);
    },
    [state, chatInputRef],
  );

  const handleRegenerate = useCallback(
    (messageId: string) => {
      // issue 974: the old answer stops being read the moment it stops being the
      // answer. Without this the voice went on reading text the transcript had
      // already replaced, over the top of the new turn — upstream bug
      // EliteaAI/elitea_issues#4995, and what the reference SPA stops in
      // `onRegenerateAnswer`.
      readAloudStop();
      void handlers.regenerateAnswer(messageId);
    },
    [handlers, readAloudStop],
  );

  const { handleCopy, copyNotice } = useCopyNotice(handlers.copyToClipboard);

  const handleDeleteAnswer = useCallback(
    (messageId: string) => {
      // issue 974: same rule as regenerate — an answer that is being deleted must
      // not keep speaking. Stopped when the dialog OPENS rather than on
      // confirm, which is also what `handleClear` does: the read is over
      // either way, and a voice still reading a message the user is being
      // asked about deleting is the defect.
      readAloudStop();
      deleteAlert.openDialog(messageId);
    },
    [deleteAlert, readAloudStop],
  );

  const handleSubmitEditedMessage = useCallback(
    (messageId: string, updatedItems: readonly { uuid?: string | undefined; content: string; item_type: string }[]) => {
      const newContent = updatedItems.find((item) => item.item_type === 'text_message')?.content ?? '';
      if (!newContent.trim()) return;
      // Was anything actually CHANGED? A save that changed nothing is a RETRY
      // of the same question (onetest ELITEA-0540, issue 980), and a retry is an
      // ordinary regeneration: sending `updated_items` for it would ask the
      // platform to rewrite a question into the text it already holds, which
      // the regeneration contract refuses outright
      // (`!emptyJSONArray(body.UpdatedItems)`, api/v2/agentexecution/route.go)
      // — so the retry would 400 for asking for a rewrite nobody wanted.
      const unchanged = messages.find((item) => item.id === messageId)?.content === newContent;
      data.setChatHistory((prev) => prev.map((item) => (item.id !== messageId ? item : { ...item, content: newContent })));
      const answer = messages.find((item) => item.questionId === messageId);
      if (answer) {
        void handlers.regenerateAnswer(answer.id, ...(unchanged ? [] : [updatedItems]));
      } else {
        void handlers.sendQuestion({ question: newContent, addressedTo: takeAddressedTo?.(newContent) ?? [] });
      }
    },
    [data, messages, handlers, takeAddressedTo],
  );

  // Routed by the card's identity (`getInterruptIdentity`), never by
  // `tool_call_id` alone: two same-name sub-agents can pause the same tool.
  // A legacy fan-out child is recognised from its own card fields downstream.
  const handleHitlResume = useCallback(
    (payload: {
      action: 'approve' | 'reject' | 'edit' | 'block_with_comment' | 'answer' | 'continue' | 'authorize' | 'skip';
      value?: string | undefined;
      toolCallId?: string | undefined;
      interruptId?: string | undefined;
      credentialRef?: string | undefined;
    }) => {
      void handlers.continueHitl({
        action: payload.action,
        ...(payload.value !== undefined ? { value: payload.value } : {}),
        // `''` is a card with no tool call (a HITL node, a fan-out member): absent.
        ...(payload.toolCallId ? { toolCallId: payload.toolCallId } : {}),
        ...(payload.interruptId !== undefined ? { interruptId: payload.interruptId } : {}),
        // FU-250: a fan-out sign-in's grant reference, never a token.
        ...(payload.action === 'authorize' && payload.credentialRef ? { credentialRef: payload.credentialRef } : {}),
      });
    },
    [handlers],
  );

  const handleContinueMcpExecution = useCallback(
    (messageId: string, addToIgnoreList?: boolean, authorizationRequestId?: string) => {
      void handlers.resumeMcpFlow(messageId, addToIgnoreList, authorizationRequestId);
    },
    [handlers],
  );

  const handleContinueTokenLimit = useCallback(
    (messageId: string) => { void handlers.continueTokenLimit(messageId); },
    [handlers],
  );

  const streamingRef = useStableRef(data.streaming);
  const handleClear = useCallback(() => {
    readAloudStop();
    if (isAgentsPage) {
      // Agents-page reset is purely local — baseline never issues a network
      // call or confirmation dialog here (`ChatBox.jsx:649-695`).
      data.setChatHistory([]);
      streamingRef.current.clearConversationStreamingInfo();
      chatInputRef.current?.reset?.();
      return;
    }
    if (messages.length) deleteAlert.openDialogForAll();
  }, [isAgentsPage, data, deleteAlert, messages.length, readAloudStop, chatInputRef, streamingRef]);

  return {
    handleSend,
    handleSendStarter,
    handleRegenerate,
    handleCopy,
    copyNotice,
    handleDeleteAnswer,
    handleSubmitEditedMessage,
    handleHitlResume,
    handleContinueMcpExecution,
    handleContinueTokenLimit,
    handleClear,
  };
}
