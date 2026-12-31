import {
  ANSWER_DELTA_TYPES,
  FRAME_TYPE,
  TURN_FAILURE_TYPES,
  delegationNoticeOf,
  foldDelegationNotice,
  foldSubAgentEntry,
  mergeSteeringAll,
  subAgentEntryOf,
  type CloudSubAgentLane,
  type DelegationNotice,
  blockedNoticeOf,
  type BlockedNotice,
  type SteeringItem,
} from '@elitea/client-core/stream';

import type { ExecutionFailed, Frame, NodeEvent } from '@/features/chat/frames';
import { budgetRefusalText, budgetScopeOf, providerQuotaText, type BudgetScope } from '@/features/usage/budgetRefusal';
import { CAP_REACHED_CODE, capReachedNotice } from '@/features/chat/blockedNotice';
import { skippedOfFrame } from '@/features/chat/skippedNotice';
import {
  isToolFrame,
  mergeFanout,
  pauseOf,
  reduceToolFrame,
  type ToolStep,
  type TurnPause,
  toolWords,
} from '@/features/chat/toolActivity';

/**
 * One turn's live state, folded from execution frames.
 *
 * Wire semantics (observed, see __fixtures__/README.md):
 * - `agent_llm_chunk` / `chunk` / `AIMessageChunk` carry a DELTA of the answer;
 * - `agent_response` carries a WHOLE reply: with `finish_reason` it is the
 *   final answer (and ends the turn), without it an intermediate step;
 * - the turn ends on `pipeline_finish`, a final `agent_response`, a failure
 *   (`error`, `llm_error`, `agent_exception`, `execution.failed`) or a
 *   terminal pause (a HITL interrupt that is not a fan-out child, or
 *   `mcp_authorization_required` carrying `authorization_requests`).
 */

export type TurnPhase =
  /** POST in flight (or being retried). */
  | 'sending'
  /** Execution started; waiting for or receiving frames. */
  | 'streaming'
  | 'done'
  /** Paused for the user: an approval, an answer, or a toolkit sign-in (`pause`). */
  | 'paused'
  | 'failed';

export interface TurnError {
  message: string;
  retryable: boolean;
  /** Set when a model budget refused the turn (the thread offers the usage card). */
  budget?: BudgetScope;
  /**
   * The public failure code of an `execution.failed` frame, when it carried
   * one (a budget refusal is marked by `budget` instead). ADR-0058 E6.6: the
   * thread asks the notices route for a failure whose code maps to a notice
   * kind, or that has no code (a failure node frame); not for another code.
   */
  code?: string;
  /** The run cap a `CAP_REACHED` failure stopped at, when the server named it. */
  cap?: string;
  /**
   * The server's support reference of the request the failure came with
   * (ADR-0058 E8.13c): the refused request's `X-Elitea-Support-Ref`, or, for
   * a failure frame, the response that opened the stream. Display only.
   */
  supportRef?: string;
  /**
   * The blocked notice of the failure (client contract 1.72), shown at once:
   * the failure frame's `response_metadata.blocked_notice`, or the cap stop.
   * It has no reference yet; the route's notice of its kind adds it.
   */
  notice?: BlockedNotice;
}

export interface TurnState {
  phase: TurnPhase;
  content: string;
  /** One-line progress ("Using jira_get_issue…"), or null. */
  status: string | null;
  error: TurnError | null;
  /** Incremented when frames were lost (replay reset): refill from REST. */
  refreshRequests: number;
  /** Unknown frame types seen (dev diagnostics). */
  unknownFrames: number;
  /** Set after an intermediate response: the next delta starts a new paragraph. */
  paragraphPending: boolean;
  /** The tool calls of this turn, in start order (memory only, capped I/O). */
  tools: ToolStep[];
  /**
   * What the turn waits for. Terminal pauses set phase `paused`; a fan-out
   * child's approval and the output-limit offer are recorded while the turn
   * goes on.
   */
  pause: TurnPause | null;
  /**
   * The run was stopped (client contract 1.3 stop, from this device or
   * another): the server ends the stream with `execution.failed`
   * `CANCELLED`. It settles like a finished answer, keeping its partial text.
   */
  stopped: boolean;
  /**
   * The steering messages of this turn (client contract 1.27), in queue
   * order: from the `steer.*` frames and from the steering calls' answers.
   */
  steering: SteeringItem[];
  /**
   * Client contract 1.48: the temporary sub-agents this cloud turn started
   * (`agent_subagent`), shown as tool groups (`subAgentSteps`).
   */
  subAgents: readonly CloudSubAgentLane[];
  /** Client contract 1.60: refused or narrowed delegations (`delegation_refused` / `delegation_narrowed`), one per tool call. */
  delegationNotices: readonly DelegationNotice[];
  /**
   * What the turn could not serve (`skipped_capabilities` of the answering agent's own
   * `agent_start` or final frame, #4044): raw, read by `skippedForAnswer`. Undefined until a
   * frame names any.
   */
  skipped?: unknown;
}

/**
 * Folds steering messages into the turn, also after it ended (the REST
 * answers and the list read at the end come after the terminal frame).
 */
export function withSteering(state: TurnState, items: readonly SteeringItem[]): TurnState {
  if (items.length === 0) return state;
  return { ...state, steering: mergeSteeringAll(state.steering, items) };
}

export const INITIAL_TURN: TurnState = {
  phase: 'sending',
  content: '',
  status: null,
  error: null,
  refreshRequests: 0,
  unknownFrames: 0,
  paragraphPending: false,
  tools: [],
  pause: null,
  stopped: false,
  steering: [],
  subAgents: [],
  delegationNotices: [],
};
/** The `execution.failed` code of a run that was stopped. */
export const CANCELLED_CODE = 'CANCELLED';
export const GENERIC_FAILURE = 'The agent could not finish this reply.';
const MAX_ERROR_TEXT = 300;

const PROGRESS_TYPES: ReadonlySet<string> = new Set<string>([FRAME_TYPE.AgentStart, FRAME_TYPE.StartTask, FRAME_TYPE.AgentLlmStart, FRAME_TYPE.AgentLlmEnd]);

function textOf(content: unknown): string {
  return typeof content === 'string' ? content : '';
}

function isFanoutChildPause(node: NodeEvent): boolean {
  const meta = node.response_metadata?.metadata ?? {};
  const parent = (meta as Record<string, unknown>).parent_agent_name;
  const child = (meta as Record<string, unknown>).child_thread_id;
  return Boolean(parent) && typeof child === 'string' && child !== '';
}

function isTerminalPause(node: NodeEvent): boolean {
  if (node.type === FRAME_TYPE.McpAuthorizationRequired) {
    return Array.isArray(node.response_metadata?.authorization_requests);
  }
  return node.type === FRAME_TYPE.AgentHitlInterrupt && !isFanoutChildPause(node);
}

/** Is this the last frame of the turn (the client must then close the stream)? */
export function isTurnTerminal(frame: Frame): boolean {
  if (frame.kind === 'failed') return true;
  if (frame.kind !== 'node') return false;
  const { node } = frame;
  if (node.type === FRAME_TYPE.PipelineFinish) return true;
  if (node.type === FRAME_TYPE.AgentResponse) return Boolean(node.response_metadata?.finish_reason);
  if (TURN_FAILURE_TYPES.has(node.type)) return true;
  return isTerminalPause(node);
}

function appendDelta(state: TurnState, delta: string): TurnState {
  if (delta === '') return state;
  const sep = state.paragraphPending && state.content !== '' ? '\n\n' : '';
  return { ...state, content: state.content + sep + delta, paragraphPending: false };
}

function failureText(content: unknown): string {
  const text = textOf(content).trim();
  if (text === '') return GENERIC_FAILURE;
  return text.length > MAX_ERROR_TEXT ? `${text.slice(0, MAX_ERROR_TEXT)}…` : text;
}

/** The public code of a failure, when the frame carried one. */
function noticeCode(code: string | null | undefined): Pick<TurnError, 'code'> {
  return typeof code === 'string' && code !== '' ? { code } : {};
}

/**
 * The error of an `execution.failed` frame (not a stop). The frame's own
 * notice (`response_metadata.blocked_notice`, issue 3504) is preferred; the
 * notice derived from the code (the cap stop) is the fallback for a server
 * before client contract 1.72.
 */
function executionFailure(failure: ExecutionFailed): TurnError {
  const framed = blockedNoticeOf(failure.response_metadata);
  const notice = framed === undefined ? {} : { notice: framed };
  const budget = budgetScopeOf(failure.code);
  if (budget !== null) {
    // A policy outcome, not a fault: a plain message, and retrying cannot help. `budget` marks it for the notices route.
    return { message: budgetRefusalText(budget), retryable: false, budget, ...notice };
  }
  const providerQuota = providerQuotaText(failure.code);
  if (providerQuota !== null) {
    // The provider's own quota, not a budget of this workspace: its sentence, no usage card, and a retry cannot help.
    return { message: providerQuota, retryable: false, ...noticeCode(failure.code), ...notice };
  }
  const message = failure.safe_message?.trim() || GENERIC_FAILURE;
  if (failure.code === CAP_REACHED_CODE) {
    // A cap an administrator set: retrying cannot help; the notice names the cap.
    const cap = failure.cap?.trim();
    return { message, retryable: false, code: CAP_REACHED_CODE, notice: framed ?? capReachedNotice(), ...(cap ? { cap } : {}) };
  }
  return { message, retryable: failure.retryable === true, ...noticeCode(failure.code), ...notice };
}

export function reduceTurn(state: TurnState, frame: Frame): TurnState {
  if (frame.kind === 'steer') return withSteering(state, [frame.item]);
  // A settled turn ignores late frames.
  if (state.phase === 'done' || state.phase === 'failed' || state.phase === 'paused') return state;

  switch (frame.kind) {
    case 'failed':
      if (frame.failure.code === CANCELLED_CODE) {
        return { ...state, phase: 'done', status: null, error: null, stopped: true };
      }
      return { ...state, phase: 'failed', status: null, error: executionFailure(frame.failure) };
    case 'replay_reset':
      return { ...state, refreshRequests: state.refreshRequests + 1 };
    case 'other':
    case 'invalid':
      return { ...state, unknownFrames: state.unknownFrames + 1 };
    case 'node':
      break;
  }

  const { node } = frame;
  const started: TurnState = state.phase === 'sending' ? { ...state, phase: 'streaming' } : state;
  // The skipped list rides on frames that also do other work (agent_start, the final answer).
  const skipped = skippedOfFrame(node);
  const streaming: TurnState = skipped === undefined ? started : { ...started, skipped };
  if (node.type === FRAME_TYPE.AgentSubAgent) {
    const subAgents = foldSubAgentEntry(streaming.subAgents, subAgentEntryOf(node));
    return subAgents === streaming.subAgents ? streaming : { ...streaming, subAgents };
  }
  if (node.type === FRAME_TYPE.DelegationRefused || node.type === FRAME_TYPE.DelegationNarrowed) {
    // A notice never touches the answer's text or tool rows.
    const notice = delegationNoticeOf(node.response_metadata);
    return notice === undefined ? streaming : { ...streaming, delegationNotices: foldDelegationNotice(streaming.delegationNotices, notice) };
  }
  return reduceNode(streaming, node);
}

function reduceNode(streaming: TurnState, node: NodeEvent): TurnState {

  if (ANSWER_DELTA_TYPES.has(node.type)) {
    return appendDelta(streaming, textOf(node.content));
  }
  switch (node.type) {
    case FRAME_TYPE.AgentResponse: {
      const text = textOf(node.content);
      if (node.response_metadata?.finish_reason) {
        return {
          ...streaming,
          phase: 'done',
          status: null,
          content: text !== '' ? text : streaming.content,
          paragraphPending: false,
        };
      }
      if (text === '' || streaming.content.endsWith(text)) {
        return { ...streaming, paragraphPending: true };
      }
      return { ...appendDelta(streaming, text), paragraphPending: true };
    }
    case FRAME_TYPE.PipelineFinish: {
      const text = textOf(node.content);
      return {
        ...streaming,
        phase: 'done',
        status: null,
        content: streaming.content === '' && text !== '' ? text : streaming.content,
      };
    }
    case FRAME_TYPE.AgentRequiresConfirmation:
      // The answer stopped at the model's output limit; it still settles.
      return { ...streaming, pause: pauseOf(node) };
    default:
      break;
  }
  if (isToolFrame(node.type)) {
    const tools = reduceToolFrame(streaming.tools, node);
    if (node.type === FRAME_TYPE.AgentToolStart) {
      const started = tools.find((t) => t.status === 'running' && t.id === tools[tools.length - 1]?.id);
      const label = started?.displayName ?? started?.name;
      const busy = (started && toolWords(started.name)?.busy) ?? `Using ${label ?? 'a tool'}`;
      return { ...streaming, tools, status: `${busy}…` };
    }
    const running = tools.some((t) => t.status === 'running');
    return { ...streaming, tools, status: running ? streaming.status : null };
  }
  if (TURN_FAILURE_TYPES.has(node.type)) {
    // Client contract 1.72: a control that refused the person sends its typed notice, shown at once.
    const notice = blockedNoticeOf(node.response_metadata);
    return {
      ...streaming,
      phase: 'failed',
      status: null,
      error: { message: failureText(node.content), retryable: true, ...(notice === undefined ? {} : { notice }) },
    };
  }
  if (node.type === FRAME_TYPE.AgentHitlInterrupt || node.type === FRAME_TYPE.McpAuthorizationRequired) {
    const tools = node.type === FRAME_TYPE.McpAuthorizationRequired ? reduceToolFrame(streaming.tools, node) : streaming.tools;
    const pause = pauseOf(node);
    const merged = pause === null ? streaming.pause : mergeFanout(streaming.pause, pause);
    if (isTerminalPause(node)) return { ...streaming, tools, pause: merged, phase: 'paused', status: null };
    return { ...streaming, tools, pause: merged };
  }
  if (PROGRESS_TYPES.has(node.type) || node.type.startsWith('agent_')) return streaming;
  return { ...streaming, unknownFrames: streaming.unknownFrames + 1 };
}
