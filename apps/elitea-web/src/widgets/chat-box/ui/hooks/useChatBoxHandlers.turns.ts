/** Focused factories for ordinary ChatBox turn actions. */
import type { BlockedNotice } from "@elitea/client-core/stream";

import type { ChatMessage } from "@/features/chat-messages";
import { t } from "@/shared/i18n";
import { ROLES } from "@/shared/lib/enums";

import {
  buildDefaultMessagePayload,
  buildFailedTurnMessage,
  buildOptimisticUserMessage,
  buildSendResult,
  findActionRequiredToolAction,
  NO_STREAM_TRANSPORT,
  noticeOf,
  readServerUrl,
  resolveConversationForSend,
  resolveParticipantId,
  resolveUploadConversationId,
  toProjectIdString,
  trackMcpAuthDecision,
  tryEmit,
  uploadPendingAttachments,
  UPLOAD_FAILED,
} from "./useChatBoxHandlers.helpers";
import { addressedWithPick, isPeopleOnlyPayload } from "./useChatBoxSend.floor";
import type {
  ChatBoxHandlerDeps,
  SendQuestionParams,
  SendResult,
} from "./useChatBoxHandlers.helpers";

/**
 * The history a turn NO TRANSPORT ACCEPTED leaves behind.
 *
 * THE QUESTION STAYS. `sendQuestion` has already cleared the composer by the
 * time this runs, so the optimistic bubble is the only copy of what the person
 * typed, and `buildFailedTurnMessage` anchors the reason to it through
 * `questionId` — an error on its own no longer says which message failed.
 * Dropping it unconditionally is what made journeys 8, 9 and 12 read an empty
 * `chat-message-list`: the E2E stack serves `vite_socket_server: ""` and has no
 * runtime plane, so EVERY turn there reaches this branch.
 *
 * It is dropped in exactly one case: another user message already carries the
 * same text. That is what re-sending a question the server persisted before the
 * transport dropped produces — the refusal ("a previous agent turn is still
 * being recovered") arrives with the original already on screen, and a second
 * identical bubble is noise rather than information.
 *
 * A previous failure for the SAME question is always replaced, so a retry that
 * reuses `questionId` does not stack error bubbles.
 */
function historyAfterFailedTurn(
  previous: readonly ChatMessage[],
  questionId: string,
  question: string,
  failure: string,
  blockedNotice?: BlockedNotice,
): readonly ChatMessage[] {
  const alreadyOnScreen = previous.some(
    (message) =>
      message.id !== questionId &&
      message.role === ROLES.User &&
      message.content === question,
  );
  return [
    ...previous.filter(
      (message) =>
        message.id !== `${questionId}-error` &&
        !(alreadyOnScreen && message.id === questionId),
    ),
    buildFailedTurnMessage(questionId, failure, blockedNotice),
  ];
}

export const undeliveredText = (): string =>
  t(
    "widgets.chatBox.turnNotDelivered",
    "The message was not sent: no chat connection is available. Reload the page and try again.",
  );

/**
 * A failure text (with the refusal body's blocked notice, client contract
 * 1.123), or a non-blocking notice for a message that was delivered (to
 * people only, with run inputs no agent read).
 */
type Delivery = { readonly failure?: string; readonly blockedNotice?: BlockedNotice | undefined; readonly notice?: string; readonly editMessage?: true };

async function deliverTurn(
  deps: ChatBoxHandlerDeps,
  params: {
    readonly conversationUuid: string;
    readonly payload: Record<string, unknown>;
  },
): Promise<Delivery> {
  const outcome = deps.startStreamedExecution
    ? await deps.startStreamedExecution(params)
    : NO_STREAM_TRANSPORT;
  if (outcome.started) return {};
  // A message for people alone is stored with no turn: delivered, and never a socket turn.
  if (outcome.reason === "posted") {
    return outcome.ignored?.length ? { notice: t("widgets.chatBox.peopleOnlyNotice", "Sent to people only: no agent was asked.") } : {};
  }
  if (outcome.reason === "rejected") return { failure: outcome.message, ...noticeOf(outcome.blockedNotice), ...(outcome.editMessage ? { editMessage: true } : {}) };
  // A message for people alone must never become a turn: no socket fallback, whatever the REST start answered.
  if (isPeopleOnlyPayload(params.payload)) return { failure: undeliveredText() };
  const emitted = tryEmit(
    () =>
      deps.emitSocket("chat_predict", {
        ...params.payload,
        conversation_uuid: params.conversationUuid,
        project_id: toProjectIdString(deps.projectId),
      }),
    "chat_predict",
  );
  return emitted ? {} : { failure: undeliveredText() };
}

/**
 * The question's bubble: added, or put in place of the one shown early (same id). A new chat's question is on screen
 * before its conversation is created (#3127): the composer is already cleared, and creating the conversation and
 * uploading its files take a while. The full bubble (with the uploaded files) then replaces it.
 */
function withQuestion(previous: readonly ChatMessage[], bubble: ChatMessage): readonly ChatMessage[] {
  return previous.some((message) => message.id === bubble.id) ? previous.map((message) => (message.id === bubble.id ? bubble : message)) : [...previous, bubble];
}

/** A new chat (no conversation yet): its question shows now (#3127); `true` when it did. */
function showEarly(deps: ChatBoxHandlerDeps, bubble: ChatMessage): boolean {
  if (deps.conversationUuid) return false;
  deps.setChatHistory((prev) => withQuestion(prev, bubble));
  return true;
}

/** An abandoned send leaves no bubble, as for a chat that existed (the upload's failure says why). */
function dropEarly(deps: ChatBoxHandlerDeps, early: boolean, questionId: string): void {
  if (early) deps.setChatHistory((prev) => prev.filter((message) => message.id !== questionId));
}

/** A step before the turn (creating the chat, uploading): if it throws, the early bubble goes with the send. */
async function beforeTurn<T>(deps: ChatBoxHandlerDeps, early: boolean, questionId: string, step: () => Promise<T>): Promise<T> {
  try {
    return await step();
  } catch (failure) {
    dropEarly(deps, early, questionId);
    throw failure;
  }
}

/** Shows the turn as pending, unless the message is for people alone: nobody answers it. */
function markPendingAnswer(deps: ChatBoxHandlerDeps, questionId: string, payload: Record<string, unknown>): void {
  if (!deps.isStreamingNow && !isPeopleOnlyPayload(payload)) deps.setStreamingInfo(questionId);
}

export function createSendQuestion(
  deps: ChatBoxHandlerDeps,
): (params: SendQuestionParams) => Promise<SendResult> {
  return async ({ question, attachments, isSendingToUser, userIds, isMentioningEveryone, projectSkillIds, addressedTo, questionId: fixedQuestionId }) => {
    if (!question.trim()) return { success: false };
    const lastMessage = deps.chatHistory[deps.chatHistory.length - 1];
    const pendingAuth = findActionRequiredToolAction(lastMessage);
    trackMcpAuthDecision(
      deps.sessionDeclinedMcpServersRef,
      pendingAuth,
      readServerUrl(pendingAuth),
      true,
    );
    const questionId = fixedQuestionId ?? crypto.randomUUID();
    const participant = deps.getActiveParticipant?.() ?? null;
    const userParticipant = deps.getUserParticipant?.();
    const participantId = resolveParticipantId(participant);
    const bubble = (files?: readonly unknown[]) => buildOptimisticUserMessage(questionId, question, userParticipant, participantId, files);
    const early = showEarly(deps, bubble());
    const { conversationId: resolvedConversationUuid, createdConversation } =
      await beforeTurn(deps, early, questionId, () => resolveConversationForSend(deps, question));
    // The conversation's UUID, not its numeric id — see
    // `resolveUploadConversationId`: the object key it becomes is what
    // admission authorises the attachment against.
    const uploadConversationId = resolveUploadConversationId(
      createdConversation,
      deps.conversationUuid,
    );
    const attachmentList = await beforeTurn(deps, early, questionId, () => uploadPendingAttachments(deps, attachments, uploadConversationId));
    // The conversation is already committed on the server by this point, so it
    // is announced even though this send is being abandoned (see `SendResult`).
    if (attachmentList === UPLOAD_FAILED) {
      dropEarly(deps, early, questionId);
      return buildSendResult(createdConversation, false, questionId);
    }
    const payload = (
      deps.generateMessagePayload ?? buildDefaultMessagePayload
    )({
      question,
      questionId,
      participant,
      conversationUuid: resolvedConversationUuid,
      attachmentList,
      isSendingToUser,
      userIds,
      isMentioningEveryone,
      projectSkillIds,
      addressedTo: addressedWithPick(addressedTo, participant, { userIds, everyone: isMentioningEveryone }, deps.participants),
    });
    deps.setChatHistory((prev) => withQuestion(prev, bubble(attachmentList)));
    markPendingAnswer(deps, questionId, payload);
    const delivery: Delivery = resolvedConversationUuid
      ? await deliverTurn(deps, {
          conversationUuid: resolvedConversationUuid,
          payload,
        })
      : {
          failure: t(
            "widgets.chatBox.conversationNotCreated",
            "The message was not sent: this chat could not be created.",
          ),
        };
    const { failure } = delivery;
    if (failure !== undefined) {
      deps.setChatHistory((prev) =>
        historyAfterFailedTurn(prev, questionId, question, failure, delivery.blockedNotice),
      );
      /*
       * DEFECT this closes. `createdConversation` used to be dropped here, and
       * this branch is not rare: every deployment without a live transport
       * lands in it (`historyAfterFailedTurn`'s own note — the E2E stack serves
       * `VITE_SOCKET_SERVER: ""`), as does a turn the runtime plane refuses.
       *
       * The row is NOT hypothetical at that point. `resolveConversationForSend`
       * has already POSTed it and the server answered 201. Dropping it meant
       * the app forgot a conversation it had just created: `onConversationCreated`
       * never ran, so the route stayed on `/chat` and the rail's cached listing
       * was never invalidated. The conversation existed in the database and on
       * no screen — a reload was the only way to find it.
       *
       * `success: false` still says the TURN failed, and the failure bubble is
       * on screen; announcing the row does not contradict that.
       */
      return { ...buildSendResult(createdConversation, false, questionId), ...(delivery.editMessage ? { editMessage: true } : {}) };
    }
    return { ...buildSendResult(createdConversation, true, questionId), ...(delivery.notice !== undefined ? { notice: delivery.notice } : {}) };
  };
}

export function createDeleteAnswer(
  deps: ChatBoxHandlerDeps,
): (messageId: string) => Promise<void> {
  return async (messageId) => {
    if (!deps.triggerDeleteMessage) {
      console.warn(
        "[useChatBoxHandlers] deleteAnswer: triggerDeleteMessage not provided",
      );
      return;
    }
    const conversationId =
      deps.conversationUuid ??
      (deps.conversationId !== undefined ? String(deps.conversationId) : "");
    try {
      const result = await deps.triggerDeleteMessage({
        projectId: toProjectIdString(deps.projectId),
        id: messageId,
        conversationId,
      });
      const removed = new Set<string>(
        result?.deleted && result.deleted.length > 0
          ? result.deleted.map(String)
          : [String(messageId)],
      );
      deps.setChatHistory((prev) =>
        prev.filter((item) => !removed.has(String(item.id))),
      );
    } catch (error) {
      console.warn("[useChatBoxHandlers] deleteAnswer failed:", error);
    }
  };
}

export function createClearChat(
  deps: ChatBoxHandlerDeps,
): () => Promise<void> {
  return async () => {
    if (!deps.triggerDeleteAllMessages) {
      console.warn(
        "[useChatBoxHandlers] clearChat: triggerDeleteAllMessages not provided",
      );
      return;
    }
    const conversationId =
      deps.conversationUuid ??
      (deps.conversationId !== undefined ? String(deps.conversationId) : "");
    try {
      await deps.triggerDeleteAllMessages({
        projectId: toProjectIdString(deps.projectId),
        conversationId,
      });
      deps.setChatHistory([]);
    } catch (error) {
      console.warn("[useChatBoxHandlers] clearChat failed:", error);
    }
  };
}
