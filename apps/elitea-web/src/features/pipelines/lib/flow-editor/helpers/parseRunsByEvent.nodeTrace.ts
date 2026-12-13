/**
 * The `pipeline_node_v1` trace frames of the native runtime (#3543).
 *
 * The worker reports a deterministic node (Printer, Router, Decision,
 * Split out, Aggregate, State modifier) with ONE `agent_tool_end` frame and no
 * `agent_tool_start` (`services/elitea-worker-rust/src/agents/
 * events_pipeline_trace.rs` `project_pipeline_node`). The timeline used to
 * make steps on start frames only, so a Printer never got a step of its own,
 * and its end frame completed whatever step happened to be last.
 *
 * The frame carries the node id, the keys the node changed (`changed_keys`)
 * and those keys' new values (`tool_output`, a bounded JSON object). That is
 * enough to add the missing step, and to fill the state of the step before it
 * when that step had none: the node did not change the other keys, so their
 * values after the node are their values before it.
 */
import { isRecord } from '@/shared/lib/object';

import type { RunSocketEvent, RunTimelineEntry } from './parseRunsByEvent.support';

export interface PipelineNodeTrace {
  readonly nodeId: string;
  readonly changedKeys: readonly string[];
  /** The changed keys' new values; empty when the output was truncated or is not JSON. */
  readonly delta: Readonly<Record<string, unknown>>;
}

function stringList(value: unknown): readonly string[] {
  return Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === 'string') : [];
}

function parseDelta(raw: unknown): Readonly<Record<string, unknown>> {
  if (typeof raw !== 'string' || raw === '') return {};
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!isRecord(parsed) || Array.isArray(parsed) || parsed['_truncated'] === true) return {};
    return parsed;
  } catch {
    return {};
  }
}

/** The node trace an `agent_tool_end` frame carries, or `undefined` for an ordinary tool frame. */
export function pipelineNodeTraceOf(event: RunSocketEvent): PipelineNodeTrace | undefined {
  const trace = event.response_metadata.metadata?.pipeline_node_v1;
  if (!isRecord(trace)) return undefined;
  const nodeId = trace['node_id'];
  if (typeof nodeId !== 'string' || nodeId === '') return undefined;
  return {
    nodeId,
    changedKeys: stringList(trace['changed_keys']),
    delta: parseDelta(event.response_metadata['tool_output']),
  };
}

const hasState = (entry: RunTimelineEntry | undefined): boolean =>
  entry !== undefined && Object.keys(entry.state).length > 0;

/**
 * Gives the step before `index` the state the traced node started from, when
 * that step recorded none (an LLM, Agent or Toolkit step: only State modifier
 * steps carry a state frame). The keys the node changed are left out: their
 * old values are not in the frame, and a wrong "Before" is worse than none.
 */
export function seedPreviousStepState(timeline: RunTimelineEntry[], index: number, trace: PipelineNodeTrace): void {
  const entry = timeline[index];
  const previous = timeline[index - 1];
  if (!entry || !previous || hasState(previous) || !hasState(entry)) return;
  const changed = new Set(trace.changedKeys);
  previous.state = Object.fromEntries(Object.entries(entry.state).filter(([key]) => !changed.has(key)));
}

/**
 * The state after a traced node that has no step yet: the previous step's
 * state with the node's changes on top. Only the previous step's own state is
 * used, never an older one: a step in between (an LLM) may have changed keys
 * the timeline has no record of.
 */
export function stateAfterTracedNode(timeline: readonly RunTimelineEntry[], trace: PipelineNodeTrace): Record<string, unknown> {
  return { ...timeline.at(-1)?.state, ...trace.delta };
}
