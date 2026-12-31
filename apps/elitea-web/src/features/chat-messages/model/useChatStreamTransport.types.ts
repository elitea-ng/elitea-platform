import type { StopChatTaskParams } from '@/entities/conversation/api/conversationApi';
import type { EditorTestRun } from '@/shared/api/generated/model';
import type { ExecutionEventData } from '@/shared/api/sse';
import type { ChatMessage } from '../lib/convertMessagesToChatHistory';
import type { ChatStreamContext } from '../lib/chatStreamReducer';
import type { ChatStreamFrame } from '../lib/chatStreamFrame';
import type { ChatStreamRunStarters } from './useChatStreamRunStarters';
import type { ProjectId } from '@elitea/client-core/ids';

type SetChatHistory = (
  updater: (prev: readonly ChatMessage[]) => readonly ChatMessage[],
) => void;

/** @public What `onStreamError` is told besides the reason. */
export interface StreamErrorInfo {
  /** The reason is already a row of the conversation (a failed run): a surface that shows it again would show it twice. */
  readonly recorded: boolean;
}

/** @public Params for `useChatStreamTransport`. */
export interface UseChatStreamTransportParams {
  readonly setChatHistory: SetChatHistory;
  /**
   * The conversation currently on screen. A stream whose owner (the
   * `conversationUuid` its `start` was called with) stops matching this is
   * closed, and its frames are dropped rather than folded into the
   * conversation that is now mounted — issue #328. Leaving it undefined
   * disables the guard, which is only right for a caller that has exactly one
   * conversation for its whole lifetime.
   */
  readonly conversationUuid?: string | undefined;
  /** Identity for messages the reducer has to create, plus the participant roster. */
  readonly context?: ChatStreamContext | undefined;
  /**
   * Graph frames, for a surface that renders a run timeline (the pipeline
   * flow editor). Chat itself ignores them; forwarding is the caller's half of
   * the baseline's `onRcvAgentEvent`, see `agentGraphEvents.ts`.
   */
  readonly onAgentEvent?: ((frame: ExecutionEventData) => void) | undefined;
  /** Accepted progress/lifecycle changes invalidate the durable context read model. */
  readonly onContextChanged?: ((projectId: ProjectId) => void) | undefined;
  /** A tool call of the owned run reported back (#3744): the surface refreshes what a builder write changed. */
  readonly onToolSettled?: ((projectId: ProjectId | undefined, frame: ChatStreamFrame) => void) | undefined;
  /** The run itself failed server-side, or its stream dropped. */
  readonly onStreamError?: ((reason: string, info?: StreamErrorInfo) => void) | undefined;
  /**
   * The stream is lost for longer than the short retry ladder (`true`), or
   * works again (`false`). The surface shows a "connection lost, retrying"
   * state and a Retry button while it is `true` (`retryStream`).
   */
  readonly onConnectionChange?: ((lost: boolean) => void) | undefined;
  /**
   * A steering frame of the run this transport owns (client contract 1.27):
   * the SSE event name (`steer.queued`, `steer.injected`, `steer.dropped`)
   * and its `SteeringMessage` data.
   */
  readonly onSteerEvent?: ((event: string, frame: ExecutionEventData) => void) | undefined;
}

/**
 * @public
 *
 * `startDetailed`, `start`, `resume` and `regenerate` come from
 * `ChatStreamRunStarters`, which documents each one — including the boolean
 * every caller reads to decide whether a socket fallback is still safe.
 */
export interface UseChatStreamTransportResult extends ChatStreamRunStarters {
  /** Whether a stream is currently subscribed — drives the composer's Stop affordance. */
  readonly isStreaming: boolean;
  /** True from the moment Stop is clicked until the stream settles or Stop fails retryably. */
  readonly isStopping: boolean;
  /**
   * Detach from the current stream WITHOUT cancelling the run: close the
   * connection, cancel any pending reconnect, and leave the history alone.
   *
   * This is the conversation-switch / teardown path. It does not settle the
   * spinner because the history it would settle is the one now on screen,
   * which belongs to a different conversation.
   */
  readonly attachExistingRun: (target: { readonly projectId: ProjectId; readonly conversationUuid: string; readonly run: EditorTestRun }) => boolean;
  readonly close: () => void;
  /** Reopen a lost stream now, from the last cursor (the Retry button of the "connection lost" state). */
  readonly retryStream: () => void;
  /**
   * The user pressed Stop. Cancels the run SERVER-SIDE (`DELETE
   * /elitea_core/task/prompt_lib/{projectId}/{responseMessageId}` — the id the
   * start endpoint returned). Observe the terminal event before settling
   * the message. Keep reconnecting while cancellation is pending.
   */
  readonly stop: () => void;
  /**
   * Observe a turn that was already in flight when the page loaded (#6654).
   * Replays the execution's durable log from cursor 0 into the seeded message.
   * `false` ⇒ this transport already owns a run, so nothing was opened.
   */
  readonly reattach: (params: ChatStreamReattachParams) => boolean;
  /**
   * The project and the `response_message_id` of the run this transport owns
   * now, or `null`. The steering routes address this answer.
   */
  readonly runTarget: () => StopChatTaskParams | null;
}

/** @public The in-flight turn `reattach` observes again. */
export interface ChatStreamReattachParams {
  readonly projectId: ProjectId;
  readonly conversationUuid: string;
  readonly executionId: string;
  readonly responseMessageId: string;
  readonly questionId?: string | undefined;
  /** `append`: do not reset the seeded row (a fan-out wake continues the same response). */
  readonly replay?: 'append' | undefined;
}
