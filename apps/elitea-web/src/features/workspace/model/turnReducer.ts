/**
 * Folds the host's `agent://event` stream into what the transcript renders.
 *
 * The channel is trusted for content but not for delivery: events can arrive
 * twice, out of order, and BEFORE `agent_turn_start` has returned the turn id
 * (the host starts emitting immediately). So the state keeps, per turn, the
 * events sorted by `seq` and deduplicated, and the view is a pure fold over
 * that list. The common case (a higher seq than any seen) is applied
 * incrementally; a late lower seq re-folds from the sorted list.
 *
 * Kept compact: a `text_delta` (or `thinking_delta`) whose seq directly follows a stored run of its kind is merged
 * into it (the run then covers `seq..last`): a long answer is one stored event, an append copies a short list. The
 * channel is global (every workspace's turns), so the turns this hook did
 * not begin are kept only for the few most recently heard
 * ([`MAX_UNCLAIMED_TURNS`]): one of them may be the turn whose start has not
 * returned yet.
 */
import type { BlockedNotice, DelegationNotice } from '@elitea/client-core/stream';
import { isPlanEvent, type PlanEvent } from '@/shared/desktop/planEvents';
import type { PlanProposalPayload, PlanView } from '@/shared/desktop/planIpc';
import type { TurnModel } from '@/shared/desktop/turnModel';
import type { AgentEvent, ApprovalRequestPayload, ContextMeter, TurnErrorPayload, TurnPhase } from '@/shared/desktop/workspaceIpc';

import {
  applyChainEvent,
  continuedTurn,
  isChainEvent,
  withChainStatus,
  type ChainEvent,
  type ChainView,
} from './chainEvents';
import { appended, compact, sortedUnique, type StoredEvent } from './storedEvents';
import { endsRetry, withoutRetry, type RetryingView } from './modelRetry';
import { NO_RESUMES, resumedHere, watchResumes, withResume, type ResumeState } from './resumeEvents';
import { applySubAgentEvent, isSubAgentEvent, type SubAgentLane } from './subAgentEvents';
import type { SteerView } from './steeringEvents';
import { toolResult, withCode, type TranscriptItem } from './transcriptItem';
import { applySideEvent, isSideEvent } from './turnSideEvents';
import type { TurnUsage } from './turnUsage';

export type { TranscriptItem } from './transcriptItem';
export { latestPlan } from './latestPlan';

interface TurnDone {
  committed: boolean;
  conversationId: string;
  messageIds: string[];
  changedFiles: number;
  /** The host starts the chain's next turn by itself. */
  continuing?: true;
}

export interface TurnView extends SteerView, ChainView {
  phase: TurnPhase | null;
  message?: string;
  /** Why an ended turn stopped (`status` `done`'s `note`): `step_limit_reached`, `tool_call_limit_reached`. */
  note?: string;
  items: TranscriptItem[];
  /** Approvals still waiting for an answer, oldest first. */
  approvals: ApprovalRequestPayload[];
  /**
   * Why the turn failed: the host's `error` event (a local turn) or the cloud answer's failure. `notices`: the blocked
   * notices shown in its place (ADR-0058 decision 10), when the page already knows them (the cloud frame's notice, or
   * the notices route's answer); without them a gateway refusal's notice is built from the code (`turnBlockedNotices`).
   */
  error?: TurnErrorView;
  done?: TurnDone;
  /** The project instruction files the folder held for this turn and whether it applied them (`status` `running`, issue 3130). */
  projectInstructions?: { files: string[]; applied: boolean };
  /** The turn's commit (after `done`) did not land: "Retry" sends it again. */
  commitFailed?: { executionId: string; code: string; message: string; seq: number };
  /** The latest model call's context occupancy (the composer's meter). */
  context?: ContextMeter;
  /** The turn's tokens: its calls so far, then the host's `usage_total` (#1227). */
  usage?: TurnUsage;
  /** The agent's checklist as this turn last sent it (`plan_updated`); `null` once deleted, absent when the turn sent none. */
  plan?: PlanView | null;
  /** The plan `exit_plan_mode` proposed, waiting for Accept / Decline. */
  planProposal?: PlanProposalPayload;
  /** The person accepted a plan in this turn (its `call_id`): the session left plan mode. */
  planAccepted?: string;
  /** The model the turn runs on (from `status` `running`). */
  model?: TurnModel;
  /** The turn's read-only sub-agents, in start order: each shown under its `spawn_agent` row. */
  subAgents?: SubAgentLane[];
  /** A cloud thread's refused or narrowed delegations (client contract 1.60). */
  delegationNotices?: readonly DelegationNotice[];
  /** A model call is made again (`model_retry`): shown until the model streams again or the turn ends. */
  retrying?: RetryingView;
}

export interface TurnErrorView extends TurnErrorPayload {
  notices?: readonly BlockedNotice[];
}

interface TurnRecord {
  events: StoredEvent[];
  resolved: string[];
  view: TurnView;
  /**
   * An adopted turn's events came from the history, where consecutive text
   * deltas are one row numbered by the LAST of them: a live event at or
   * below this seq is already in it.
   */
  floor?: number;
  /** A retry saved the commit: a `commit_failed` at or below this seq no longer shows. */
  savedThrough?: number;
}

export interface TurnsState {
  activeTurnId: string | null;
  turns: Record<string, TurnRecord>;
  /** The turns this session started, oldest first (the channel also carries other sessions' turns). */
  begun: string[];
  /** Turns heard of but not begun here, least recently heard first; at most `MAX_UNCLAIMED_TURNS`. */
  unclaimed: string[];
  /** The thread's recorded turns that ran when the app stopped, as this page follows them (`resumeEvents.ts`). */
  resumes: ResumeState;
}

export type TurnAction =
  /** `resumedFrom`: Continue on that recorded turn started it (no prompt of the person). */
  | { type: 'begin'; turnId: string; resumedFrom?: string }
  /** The page's recorded turns: a host resume of one becomes the active turn. */
  | { type: 'watch'; turnIds: readonly string[] }
  | { type: 'event'; event: AgentEvent }
  | { type: 'approval-resolved'; turnId: string; requestId: string }
  /**
   * A retried commit was saved, or the host has nothing left to retry
   * (refused with no new `commit_failed`): the turn no longer offers "Retry".
   */
  | { type: 'commit-saved'; turnId: string }
  /** A turn still running that this session did not start (the thread was reopened): its recorded events, then live ones. */
  | { type: 'adopt'; turnId: string; events: readonly AgentEvent[] }
  | { type: 'reset' };

export const initialTurnsState: TurnsState = { activeTurnId: null, turns: {}, begun: [], unclaimed: [], resumes: NO_RESUMES };

/**
 * How many turns not begun here are kept. Only one of this hook's turns can
 * be starting at a time; the rest are other workspaces' turns on the shared
 * channel, which this hook never shows.
 */
export const MAX_UNCLAIMED_TURNS = 4;

const EMPTY_VIEW: TurnView = { phase: null, items: [], approvals: [] };

const TERMINAL: readonly TurnPhase[] = ['done', 'cancelled', 'error'];

export function isTerminalPhase(phase: TurnPhase | null): boolean {
  return phase !== null && TERMINAL.includes(phase);
}

type EventOf<K extends AgentEvent['kind']> = Extract<AgentEvent, { kind: K }>;

function onStatus(view: TurnView, event: EventOf<'status'>): TurnView {
  let next: TurnView = { ...view, phase: event.payload.phase };
  if (event.payload.message !== undefined) next.message = event.payload.message;
  else delete next.message;
  if (event.payload.project_instructions !== undefined) next.projectInstructions = { files: event.payload.project_instructions, applied: event.payload.project_instructions_applied !== false };
  if (event.payload.model !== undefined) next.model = event.payload.model;
  if (event.payload.note !== undefined) next.note = event.payload.note;
  next = withChainStatus(next, event.payload);
  if (isTerminalPhase(event.payload.phase)) return withoutProposal({ ...next, approvals: [] });
  return next;
}

function withoutProposal(view: TurnView): TurnView {
  if (view.planProposal === undefined) return view;
  const { planProposal: _answered, ...rest } = view;
  return rest;
}

function onPlanProposed(view: TurnView, event: EventOf<'plan_proposed'>, resolved: readonly string[]): TurnView {
  if (resolved.includes(event.payload.request_id) || isTerminalPhase(view.phase)) return view;
  return { ...view, planProposal: event.payload };
}

function onTextDelta(view: TurnView, event: EventOf<'text_delta'>): TurnView {
  const last = view.items[view.items.length - 1];
  if (last?.type === 'text') {
    const merged: TranscriptItem = { ...last, text: last.text + event.payload.text };
    return { ...view, items: [...view.items.slice(0, -1), merged] };
  }
  return { ...view, items: [...view.items, { type: 'text', key: `t${event.seq}`, text: event.payload.text }] };
}

function onToolCall(view: TurnView, event: EventOf<'tool_call'>): TurnView {
  const { call_id: callId, tool, args_summary: argsSummary, remote } = event.payload;
  if (view.items.some((item) => item.type === 'tool' && item.callId === callId)) return view;
  return { ...view, items: [...view.items, { type: 'tool', key: `c${callId}`, callId, tool, argsSummary, remote }] };
}

/** A sign-in card belongs to its tool call: once the call ends (its wait timed out, say), the card goes. */
function onToolResult(view: TurnView, event: EventOf<'tool_result'>): TurnView {
  const callId = event.payload.call_id;
  const answered = withToolResult(view, event);
  const next = answered.planProposal?.call_id === callId ? withoutProposal(answered) : answered;
  if (!next.approvals.some((a) => a.call_id === callId)) return next;
  return { ...next, approvals: next.approvals.filter((a) => a.call_id !== callId) };
}

function withToolResult(view: TurnView, event: EventOf<'tool_result'>): TurnView {
  const { call_id: callId, ok, summary, truncated, thumbnail, code } = event.payload;
  const result = withCode(toolResult(ok, summary, truncated, thumbnail), code);
  const index = view.items.findIndex((item) => item.type === 'tool' && item.callId === callId);
  if (index === -1) {
    // A result with no call (the call was lost): still show it, honestly unnamed.
    const orphan: TranscriptItem = { type: 'tool', key: `c${callId}`, callId, tool: callId, argsSummary: '', remote: false, result };
    return { ...view, items: [...view.items, orphan] };
  }
  return { ...view, items: view.items.map((item, i) => (i === index && item.type === 'tool' ? { ...item, result } : item)) };
}

function onApprovalRequest(view: TurnView, event: EventOf<'approval_request'>, resolved: readonly string[]): TurnView {
  const id = event.payload.request_id;
  if (resolved.includes(id) || view.approvals.some((a) => a.request_id === id) || isTerminalPhase(view.phase)) return view;
  return { ...view, approvals: [...view.approvals, event.payload] };
}

function onDone(view: TurnView, event: EventOf<'done'>): TurnView {
  const {
    committed,
    conversation_id: conversationId,
    message_ids: messageIds,
    changed_files: changedFiles,
    continuing,
  } = event.payload;
  const done: TurnDone = {
    committed,
    conversationId,
    messageIds,
    changedFiles,
    ...(continuing === true ? { continuing } : {}),
  };
  return withoutProposal({ ...view, done, approvals: [] });
}

function applyPlanEvent(view: TurnView, event: PlanEvent, resolved: readonly string[]): TurnView {
  switch (event.kind) {
    case 'plan_updated':
      return { ...view, plan: event.payload.plan };
    case 'plan_proposed':
      return onPlanProposed(view, event, resolved);
    case 'plan_accepted':
      return { ...withoutProposal(view), planAccepted: event.payload.call_id };
  }
}

type AsideEvent = PlanEvent | ChainEvent | Parameters<typeof applySideEvent>[1] | Parameters<typeof applySubAgentEvent>[1];

/** The events beside the transcript's main line: the plan, the meter, reasoning, a model call's retry, sub-agents, an unattended chain. */
function isAsideEvent(event: AgentEvent): event is AsideEvent {
  return isPlanEvent(event) || isSideEvent(event) || isSubAgentEvent(event) || isChainEvent(event);
}

function applyAsideEvent(view: TurnView, event: AsideEvent, resolved: readonly string[]): TurnView {
  if (isPlanEvent(event)) return applyPlanEvent(view, event, resolved);
  if (isChainEvent(event)) return applyChainEvent(view, event);
  if (isSideEvent(event)) return applySideEvent(view, event);
  return applySubAgentEvent(view, event);
}

function applyEvent(before: TurnView, event: AgentEvent, resolved: readonly string[]): TurnView {
  const view = endsRetry(event) ? withoutRetry(before) : before;
  if (isAsideEvent(event)) return applyAsideEvent(view, event, resolved);
  switch (event.kind) {
    case 'status':
      return onStatus(view, event);
    case 'text_delta':
      return onTextDelta(view, event);
    case 'tool_call':
      return onToolCall(view, event);
    case 'tool_result':
      return onToolResult(view, event);
    case 'approval_request':
      return onApprovalRequest(view, event, resolved);
    case 'approval_closed':
      return { ...view, approvals: view.approvals.filter((a) => a.request_id !== event.payload.request_id) };
    case 'error':
      return withoutProposal({ ...view, error: event.payload, approvals: [] });
    case 'done':
      return onDone(view, event);
    case 'commit_failed': {
      const { execution_id: executionId, code, message } = event.payload;
      return { ...view, commitFailed: { executionId, code, message, seq: event.seq } };
    }
  }
}

function fold(events: readonly AgentEvent[], resolved: readonly string[]): TurnView {
  return events.reduce((view, event) => applyEvent(view, event, resolved), EMPTY_VIEW);
}

/** `view` without a commit failure a retry has since saved. */
function withoutSaved(view: TurnView, savedThrough: number | undefined): TurnView {
  if (view.commitFailed === undefined || savedThrough === undefined || view.commitFailed.seq > savedThrough) return view;
  const { commitFailed: _saved, ...rest } = view;
  return rest;
}

function withoutResolved(view: TurnView, requestId: string): TurnView {
  const next = { ...view, approvals: view.approvals.filter((a) => a.request_id !== requestId) };
  return next.planProposal?.request_id === requestId ? withoutProposal(next) : next;
}

/**
 * The view of a recorded turn (`thread_history`): its events folded exactly
 * as live ones. Nothing in it waits for an answer any more, so it carries
 * no approvals.
 */
export function replayView(events: readonly AgentEvent[]): TurnView {
  return withoutProposal({ ...fold(sortedUnique(events), []), approvals: [] });
}

/** Keep `turnId` as the most recently heard unclaimed turn; forget the oldest past the bound. */
function heardUnclaimed(state: TurnsState, turnId: string): Pick<TurnsState, 'turns' | 'unclaimed'> {
  if (state.begun.includes(turnId)) return state;
  const unclaimed = [...state.unclaimed.filter((id) => id !== turnId), turnId];
  if (unclaimed.length <= MAX_UNCLAIMED_TURNS) return { turns: state.turns, unclaimed };
  const dropped = unclaimed.slice(0, unclaimed.length - MAX_UNCLAIMED_TURNS);
  const turns = { ...state.turns };
  for (const id of dropped) delete turns[id];
  return { turns, unclaimed: unclaimed.slice(-MAX_UNCLAIMED_TURNS) };
}

function reduceEvent(state: TurnsState, event: AgentEvent): TurnsState {
  const record = state.turns[event.turn_id] ?? { events: [], resolved: [], view: EMPTY_VIEW };
  if (record.floor !== undefined && event.seq <= record.floor) return state;
  const last = record.events[record.events.length - 1];
  let next: TurnRecord;
  if (last === undefined || event.seq > last.last) {
    next = { ...record, events: appended(record.events, event), view: applyEvent(record.view, event, record.resolved) };
  } else if (record.events.some((seen) => seen.seq <= event.seq && event.seq <= seen.last)) {
    return state; // a duplicate delivery
  } else {
    const events = compact([...record.events, event].sort((a, b) => a.seq - b.seq));
    next = { ...record, events, view: fold(events, record.resolved) };
  }
  next = { ...next, view: withoutSaved(next.view, next.savedThrough) };
  const kept = heardUnclaimed(state, event.turn_id);
  return { ...state, unclaimed: kept.unclaimed, turns: { ...kept.turns, [event.turn_id]: next } };
}

function commitSaved(state: TurnsState, turnId: string): TurnsState {
  const record = state.turns[turnId];
  if (record?.view.commitFailed === undefined) return state;
  const savedThrough = record.view.commitFailed.seq;
  return { ...state, turns: { ...state.turns, [turnId]: { ...record, savedThrough, view: withoutSaved(record.view, savedThrough) } } };
}

/** `turnId` becomes the active turn; the one active before it stays in `earlier`. */
function begin(state: TurnsState, turnId: string): TurnsState {
  const begun = state.begun.includes(turnId) ? state.begun : [...state.begun, turnId];
  return { ...state, activeTurnId: turnId, begun, unclaimed: state.unclaimed.filter((id) => id !== turnId) };
}

/** One event; a `turn_continued` on a turn this hook began (or a host resume of a watched one) also makes the next turn the active one. */
function onEvent(state: TurnsState, event: AgentEvent): TurnsState {
  const next = reduceEvent(state, event);
  if (next === state) return state;
  const continued = continuedTurn(next.begun, event);
  return withResume(continued === null ? next : begin(next, continued), event, begin);
}

export function turnReducer(state: TurnsState, action: TurnAction): TurnsState {
  switch (action.type) {
    case 'begin':
      return begin(resumedHere(state, action.resumedFrom, action.turnId), action.turnId);
    case 'watch':
      return watchResumes(state, action.turnIds, begin);
    case 'reset':
      return { ...initialTurnsState, resumes: { ...NO_RESUMES, watched: state.resumes.watched, moved: state.resumes.moved } };
    case 'adopt': {
      const events = sortedUnique(action.events);
      const floor = events[events.length - 1]?.seq ?? -1;
      const record: TurnRecord = { events: compact(events), resolved: [], view: fold(events, []), floor };
      return begin({ ...state, turns: { ...state.turns, [action.turnId]: record } }, action.turnId);
    }
    case 'event':
      return onEvent(state, action.event);
    case 'commit-saved':
      return commitSaved(state, action.turnId);
    case 'approval-resolved': {
      const record = state.turns[action.turnId];
      if (record === undefined) return state;
      const resolved = [...record.resolved, action.requestId];
      const next: TurnRecord = { ...record, resolved, view: withoutResolved(record.view, action.requestId) };
      return { ...state, turns: { ...state.turns, [action.turnId]: next } };
    }
  }
}

/** A turn that Continue here started is marked `resumed` (it has no prompt of the person). */
function shown(state: TurnsState, turnId: string): TurnView {
  const view = state.turns[turnId]?.view ?? EMPTY_VIEW;
  return state.resumes.started.includes(turnId) ? { ...view, resumed: true } : view;
}

export function activeView(state: TurnsState): TurnView {
  return state.activeTurnId === null ? EMPTY_VIEW : shown(state, state.activeTurnId);
}

/** The turns this session started before the active one, oldest first: the thread's earlier exchanges. */
export function earlierViews(state: TurnsState): { turnId: string; view: TurnView }[] {
  return state.begun
    .filter((turnId) => turnId !== state.activeTurnId)
    .map((turnId) => ({ turnId, view: shown(state, turnId) }));
}
