/**
 * The events of one turn of the console assistant, read into what the panel
 * shows: the answer text, the plan cards, and how the turn ended.
 *
 * The events are the chat's own frames (`execution.node_event`) read from the
 * turn's `events_url`. The panel reads four things from them (the answer text,
 * the result of a plan tool, the end, a failure) and ignores every other frame,
 * so a frame it does not know changes nothing.
 */
import { ANSWER_DELTA_TYPES, FRAME_TYPE, TURN_FAILURE_TYPES, type EventData } from '@elitea/client-core/stream';

import { planCardOf, type PlanCardData } from './planOutput';

export type TurnItem =
  | { readonly kind: 'user'; readonly id: string; readonly text: string }
  | { readonly kind: 'answer'; readonly id: string; readonly text: string }
  | { readonly kind: 'plan'; readonly id: string; readonly plan: PlanCardData }
  | { readonly kind: 'failed'; readonly id: string };

export interface TurnState {
  readonly items: readonly TurnItem[];
  /** True from the start of a turn until its last event. */
  readonly running: boolean;
  /** An answer text of the turn came as pieces; a whole copy after them adds nothing. */
  readonly streamed: boolean;
}

export const EMPTY_TURN: TurnState = { items: [], running: false, streamed: false };

/** The question the person asked starts a turn. */
export function turnStarted(state: TurnState, question: string, id: string): TurnState {
  return { items: [...state.items, { kind: 'user', id, text: question }], running: true, streamed: false };
}

function lastIsAnswer(items: readonly TurnItem[]): boolean {
  return items[items.length - 1]?.kind === 'answer';
}

function appendAnswer(items: readonly TurnItem[], piece: string, id: string): readonly TurnItem[] {
  const last = items[items.length - 1];
  if (last?.kind === 'answer') return [...items.slice(0, -1), { ...last, text: last.text + piece }];
  return [...items, { kind: 'answer', id, text: piece }];
}

function toolOutputOf(frame: EventData): { readonly name: unknown; readonly output: unknown } {
  const meta = frame['response_metadata'];
  const record = typeof meta === 'object' && meta !== null ? (meta as Readonly<Record<string, unknown>>) : {};
  return { name: record['tool_name'], output: record['tool_output'] ?? record['tool_outputs'] ?? frame['content'] };
}

function withPlan(state: TurnState, frame: EventData, id: string): TurnState {
  const { name, output } = toolOutputOf(frame);
  const plan = planCardOf(name, output);
  if (plan === null || state.items.some((item) => item.kind === 'plan' && item.plan.id === plan.id)) return state;
  return { ...state, items: [...state.items, { kind: 'plan', id, plan }] };
}

function ended(state: TurnState, content: string, id: string): TurnState {
  const whole = !state.streamed && content !== '' && !lastIsAnswer(state.items);
  return {
    items: whole ? appendAnswer(state.items, content, id) : state.items,
    running: false,
    streamed: state.streamed,
  };
}

const END_TYPES: ReadonlySet<string> = new Set([
  FRAME_TYPE.AgentResponse,
  FRAME_TYPE.FullMessage,
  FRAME_TYPE.PipelineFinish,
]);

/** One frame of the turn's stream. `id` names an item this frame may add. */
export function turnFrame(state: TurnState, frame: EventData, id: string): TurnState {
  const type = frame['type'];
  if (typeof type !== 'string') return state;
  const content = typeof frame['content'] === 'string' ? frame['content'] : '';
  if (ANSWER_DELTA_TYPES.has(type)) {
    return content === '' ? state : { ...state, items: appendAnswer(state.items, content, id), streamed: true };
  }
  if (type === FRAME_TYPE.AgentToolEnd) return withPlan(state, frame, id);
  if (TURN_FAILURE_TYPES.has(type)) return turnFailed(state, id);
  return END_TYPES.has(type) ? ended(state, content, id) : state;
}

/** The turn failed, or its stream ended in an error. */
export function turnFailed(state: TurnState, id: string): TurnState {
  if (!state.running) return state;
  return { items: [...state.items, { kind: 'failed', id }], running: false, streamed: state.streamed };
}
