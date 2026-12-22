/**
 * Ends the in-flight state of a chat message when the transport gives up, and
 * — when there is nothing in flight to end — puts the failure on screen at all.
 *
 * Split out of `model/useChatStreamTransport.ts` to keep that file inside the
 * §3.5 file-length budget of 400 lines. The HITL resume path added the
 * `subscribeToRun` and `resume` callbacks, which pushed it to 415.
 */
import { t } from '@/shared/i18n';
import { ROLES } from '@/shared/lib/enums';

import { blockedNoticeOf, type BlockedNotice } from '@elitea/client-core/stream';

import type { ExecutionEventData } from '@/shared/api/sse';

import { participantAuthorFields } from './answerAuthor';
import { settleSubAgents } from './chatStreamSubAgentFrames';
import { settleContextProgress } from './chatStreamToolAction';
import { nowIso, type ChatStreamContext } from './chatStreamShared';
import type { ChatMessage } from './convertMessagesToChatHistory';

/**
 * What a failure says beyond its text: the public code, the run cap of a
 * CAP_REACHED failure (`cap`) and the typed blocked notice of a control's
 * refusal (`response_metadata.blocked_notice`, ADR-0058 decision 10).
 */
export interface StreamFailureDetail {
  readonly code?: string | undefined;
  readonly cap?: string | undefined;
  readonly blockedNotice?: BlockedNotice | undefined;
}

function failureFields(detail: StreamFailureDetail | undefined): Partial<Pick<ChatMessage, 'failureCode' | 'failureCap' | 'blockedNotice'>> {
  return {
    ...(detail?.code !== undefined ? { failureCode: detail.code } : {}),
    ...(detail?.cap !== undefined ? { failureCap: detail.cap } : {}),
    ...(detail?.blockedNotice !== undefined ? { blockedNotice: detail.blockedNotice } : {}),
  };
}

/**
 * Clear the in-flight flags on whatever is still streaming.
 *
 * A transport failure leaves the run's message spinning forever otherwise:
 * the frames that would have ended it are exactly the ones that stopped
 * arriving.
 *
 * Returns the SAME array when nothing was in flight, which is what lets
 * `recordStreamFailure` below tell "settled a message" from "there was no
 * message to settle" without a second pass over the history.
 */
export function settleInFlight(history: readonly ChatMessage[], exception?: unknown, failure?: StreamFailureDetail): readonly ChatMessage[] {
  let changed = false;
  const next = history.map((message) => {
    if (!message.isStreaming && !message.isLoading) return message;
    changed = true;
    const subAgents = settleSubAgents(message.subAgents);
    return {
      ...message,
      // A lane the stream never ended stops with it, as at a terminal frame.
      ...(subAgents === undefined ? {} : { subAgents }),
      isStreaming: false,
      isLoading: false,
      isRegenerating: false,
      toolActions: settleContextProgress(message.toolActions),
      ...(exception !== undefined ? { exception } : {}),
      ...failureFields(failure),
    };
  });
  return changed ? next : history;
}

/**
 * Read the sentence the server actually sent with `execution.failed`.
 *
 * The payload is `{code, safe_message, retryable}` for every producer of that
 * event — `internal/application/output/runtime_failure.go:163-167` builds the
 * browser data for a runtime refusal, and the two canned failures in
 * `internal/infra/db/repos/command_outbox.go:29-30` (plus the index-ingest one
 * in `index_ingest_jobs.go:32`) spell out the same three keys. `safe_message`
 * is the only human sentence in it, so it is what the user sees; `code` (e.g.
 * `UNSUPPORTED_CAPABILITY`) is a poor second, but it is still the difference
 * between naming the refusal and hiding it.
 *
 * NOT read: `error`, which is what this was reading before and is a key
 * nothing writes. It is absent from all three producers, and the socket-shaped
 * `error` / `llm_error` frames that share this envelope do not use it either —
 * `chatStreamTurnFrames.ts:309` takes their reason from `content` /
 * `exception`. Reading a key no producer sends is how a refusal with a perfectly
 * good sentence in it reached the user as "The agent run failed."
 */
export function runtimeFailureReason(frame: ExecutionEventData): string {
  for (const key of ['safe_message', 'code'] as const) {
    const value = frame[key];
    if (typeof value === 'string' && value.trim() !== '') return value;
  }
  return t('chatMessages.stream.runFailed', 'The agent run failed.');
}

/**
 * The detail of an `execution.failed` frame: its code, its run cap, and the
 * typed blocked notice of `response_metadata.blocked_notice` (client
 * contract 1.72; sent on this frame since issue 2679), read with the shared
 * parser. A frame without a notice (a server before 1.72, or a failure that
 * is no control's refusal) keeps the code: the answer then derives its
 * notice from the code and the notices route, as before.
 */
export function executionFailureDetail(frame: ExecutionEventData): StreamFailureDetail {
  const code = frame['code'], cap = frame['cap'];
  const blockedNotice = blockedNoticeOf(frame.response_metadata);
  return {
    ...(typeof code === 'string' ? { code } : {}),
    ...(typeof cap === 'string' && cap !== '' ? { cap } : {}),
    ...(blockedNotice === undefined ? {} : { blockedNotice }),
  };
}

/**
 * Make a failure visible in the transcript, whether or not a message existed.
 *
 * A refusal can arrive BEFORE any progress frame — a runtime that rejects the
 * agent profile emits `execution.failed` as the first and only event of the
 * run. The reducer creates the assistant message on the first frame it folds
 * in (`chatStreamShared.ts`'s `createAssistantMessage`), so at that point the
 * history holds the user's question and nothing else: `settleInFlight` matches
 * nothing, returns the history unchanged, and the composer re-enables over an
 * empty transcript. Measured on a live stack against the native Rust runtime,
 * whose `UNSUPPORTED_CAPABILITY` refusal was durably recorded in
 * `elitea_runtime.execution_replay_events` and rendered as nothing at all.
 *
 * The message is therefore appended, carrying the reason as `exception` — the
 * shape `ApplicationAnswer` renders through `ErrorTrace`, which takes a plain
 * string as its headline.
 */
export function recordStreamFailure(
  history: readonly ChatMessage[],
  exception: unknown,
  context: ChatStreamContext | undefined,
  /** The question this refused turn answered — the transport's, since no frame supplied one. */
  questionId?: string,
  /** Use the accepted run's persisted answer identity before its first frame. */
  responseMessageId?: string,
  failure?: StreamFailureDetail,
): readonly ChatMessage[] {
  const settled = settleInFlight(history, exception, failure);
  if (settled !== history) return settled;
  const identity = context ?? {};
  return [
    ...history,
    {
      id: responseMessageId ?? crypto.randomUUID(),
      role: ROLES.Assistant,
      name: identity.name ?? '',
      content: '',
      createdAt: nowIso(identity),
      isStreaming: false,
      isLoading: false,
      exception,
      ...failureFields(failure),
      ...(questionId !== undefined ? { questionId } : {}),
      ...(identity.participantId !== undefined ? { participantId: identity.participantId } : {}),
      ...participantAuthorFields(identity.participants ?? [], identity.participantId),
      ...(identity.avatar !== undefined ? { avatar: identity.avatar } : {}),
    },
  ];
}
