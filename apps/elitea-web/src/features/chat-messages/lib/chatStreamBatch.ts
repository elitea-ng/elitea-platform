import type { ChatMessage } from './convertMessagesToChatHistory';
import { SocketMessageType, type ChatStreamFrame } from './chatStreamFrame';
import { applyChatStreamFrame, type ChatStreamContext } from './chatStreamReducer';
import { resetTurnForReplay, stampExecution } from './chatStreamReattach';

/**
 * High-frequency SSE delta/chunk frame types whose `setChatHistory` commits
 * are coalesced per `requestAnimationFrame` in `useChatStreamTransport`.
 */
const BATCHABLE_DELTA_FRAME_TYPES: ReadonlySet<string> = new Set<string>([
  SocketMessageType.AgentLlmChunk,
  SocketMessageType.Chunk,
  SocketMessageType.AIMessageChunk,
  SocketMessageType.AgentResultChunk,
  SocketMessageType.AgentToolOutputChunk,
]);

export function isBatchableDeltaFrame(frame: ChatStreamFrame): boolean {
  return typeof frame.type === 'string' && BATCHABLE_DELTA_FRAME_TYPES.has(frame.type);
}

export interface QueuedChatStreamFrame {
  readonly frame: ChatStreamFrame;
  readonly replayInto: string | undefined;
  readonly responseId: string | undefined;
  readonly executionId: string | undefined;
  readonly generation: string | undefined;
}

/**
 * Folds one queued frame into `prev` history, preserving replay reset,
 * execution-generation binding, and execution stamping semantics.
 */
export function applyQueuedChatFrame(
  prev: readonly ChatMessage[],
  entry: QueuedChatStreamFrame,
  context: ChatStreamContext,
): readonly ChatMessage[] {
  const { frame, replayInto, responseId, executionId, generation } = entry;
  const replayed = replayInto === undefined ? prev : resetTurnForReplay(prev, replayInto);
  const owned =
    generation &&
    replayed.some((message) => message.id === responseId && message.executionGeneration !== generation)
      ? replayed.map((message) =>
          message.id === responseId
            ? {
                ...message,
                executionGeneration: generation,
                isStreaming: true,
                isLoading: true,
                delegationNotices: undefined,
                failureCode: undefined,
                failureCap: undefined,
                blockedNotice: undefined,
                exception: undefined,
              }
            : message,
        )
      : replayed;
  return stampExecution(applyChatStreamFrame(owned, frame, context), responseId, executionId);
}

export function applyQueuedChatBatch(
  prev: readonly ChatMessage[],
  batch: readonly QueuedChatStreamFrame[],
  context: ChatStreamContext,
): readonly ChatMessage[] {
  let next = prev;
  for (const entry of batch) {
    next = applyQueuedChatFrame(next, entry, context);
  }
  return next;
}
