/**
 * The persisted trace-step rows, turned back into the `meta.tool_calls` shape
 * the message normaliser already knows how to render.
 *
 * ── WHY THIS EXISTS ────────────────────────────────────────────────────────
 *
 * Tool-call detail used to live on `chat_message_group.meta`, and
 * `normaliseAssistantMessage` still builds a turn's `toolActions[]` from
 * `meta.thinking_steps` / `meta.tool_calls` (`buildToolActions`). The
 * trace-step migration moved that detail into its own
 * `<tenant>.chat_message_trace_step` table — `agent_trace.go` writes it, and
 * the conversation read deliberately stops carrying it (asserted by
 * `chat.tail-trace-steps.spec.ts`'s "conversation details carry no tool_calls
 * or thinking_steps"). So a reloaded conversation had an EMPTY `toolActions`
 * for every turn, `ApplicationAnswerThinking` returned `null` on
 * `!actions.length`, and the "Thought for …" panel that holds the pins was not
 * rendered at all — #951.
 *
 * `GET /elitea_core/message_traces/…` serves the rows. This module maps them
 * back onto `ToolCallStepWire` so the existing builder — with all of its
 * toolkit-name, toolkit-type, icon and sub-agent-collapsing rules — does the
 * rest, rather than a second renderer growing its own copy of them. The map is
 * Go's own `reconstructCurrentAgentTrace` (`agent_trace.go`), which rebuilds
 * the same wire entry from the same columns.
 *
 * ── THE HEAVY FIELDS ARE FETCHED ON OPEN, NOT LISTED ───────────────────────
 *
 * The listing is deliberately light: `tool_inputs`, `tool_output`, `text` and
 * `thinking` are TOASTed and are served one row at a time by
 * `GET /elitea_core/message_trace/…` instead. So every restored step carries
 * its ROW IDENTITY (`trace_step_id` / `trace_message_group_id`) and `ToolModal`
 * fetches that one row's body when the reader opens the pin
 * (`model/traceStepDetail.tsx`) — the same two-call split `RunHistoryTrace`
 * already uses over these two routes.
 *
 * That identity is also what lets a THINKING step survive: `buildToolActions`
 * drops a thinking step with no `text` (a transition marker), and the listing
 * never carries text — so a restored one would vanish. `buildLlmToolAction`
 * keeps it when the row identity is present, because the listing has already
 * excluded the blank ones (`has_visible_content`): a listed thinking row is
 * one that HAS something to show, just not in this projection.
 */
import { idOrNone } from '@elitea/client-core/ids';
import type { ThinkingStepWire, ToolCallStepWire } from './wire';

/**
 * One row of the light `message_traces` listing, read structurally rather than
 * against the generated zod type: this module is in `entities/`, and the
 * generated model lives behind the shared API layer.
 */
export interface TraceStepRow {
  readonly id: string;
  readonly message_group_id: string;
  readonly kind: string;
  readonly tool_name?: string | null;
  readonly model_name?: string | null;
  readonly finish_reason?: string | null;
  readonly parent_agent_name?: string | null;
  readonly parent_agent_call_id?: string | null;
  readonly started_at?: string | null;
  readonly finished_at?: string | null;
  readonly is_error?: boolean;
  readonly attrs?: Record<string, unknown> | null;
}

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function text(value: unknown): string | undefined {
  return typeof value === 'string' && value !== '' ? value : undefined;
}

/**
 * One `tool_call` row as the wire entry `buildToolActions` consumes.
 *
 * `metadata` and `tool_meta` come straight out of the bounded `attrs` sidecar
 * the writer put them in, with the row's own hierarchy columns layered on top
 * — the same precedence `reconstructCurrentAgentTrace` applies.
 */
const PIPELINE_ATTR_KEYS = [
  'node_type',
  'language',
  'code_lifecycle_v1',
  'code_result_v1',
  'pipeline_node_v1',
  'fanout_summary_v1',
  'fanout_v1',
  'pipeline_state_v1',
  'is_pipeline',
  'parent_agent_path',
  'sibling_ordinal',
] as const;

const THINKING_PIPELINE_META_KEYS = [
  'node_type',
  'langgraph_node',
  'original_name',
  'pipeline_node_v1',
] as const;

function buildStepMetadata(row: TraceStepRow, attrs: Record<string, unknown>): Record<string, unknown> {
  const metadata: Record<string, unknown> = { ...record(attrs['metadata']) };
  const parentAgentName = text(row.parent_agent_name);
  const parentAgentCallId = text(row.parent_agent_call_id);
  const modelName = text(row.model_name);
  if (parentAgentName !== undefined) metadata['parent_agent_name'] = parentAgentName;
  if (parentAgentCallId !== undefined) metadata['parent_agent_call_id'] = parentAgentCallId;
  if (metadata['model_name'] === undefined && modelName !== undefined) metadata['model_name'] = modelName;
  for (const key of PIPELINE_ATTR_KEYS) {
    if (metadata[key] === undefined && attrs[key] !== undefined) metadata[key] = attrs[key];
  }
  return metadata;
}

function traceStepErrorFields(
  row: TraceStepRow,
  status: string | undefined,
  finishReason: string | undefined,
): { readonly is_error?: true; readonly status?: string; readonly finish_reason?: string } {
  const isError = row.is_error === true || finishReason === 'error' || status === 'failed';
  return {
    ...(status !== undefined ? { status } : {}),
    ...(finishReason !== undefined ? { finish_reason: finishReason } : {}),
    ...(isError ? { is_error: true as const, ...(status === undefined ? { status: 'error' } : {}) } : {}),
  };
}

function toToolCallStep(row: TraceStepRow): ToolCallStepWire {
  const attrs = record(row.attrs) ?? {};
  const metadata = buildStepMetadata(row, attrs);
  const toolMeta = record(attrs['tool_meta']);
  const status = text(attrs['status']) ?? text(metadata['status']);
  const finishReason = text(attrs['finish_reason']) ?? text(metadata['finish_reason']) ?? text(row.finish_reason);
  return {
    trace_step_id: row.id,
    trace_message_group_id: row.message_group_id,
    tool_run_id: `trace-${String(row.id)}`,
    tool_name: text(row.tool_name) ?? 'Tool Call',
    metadata,
    ...(toolMeta === undefined ? {} : { tool_meta: toolMeta }),
    ...(row.started_at ? { timestamp_start: row.started_at } : {}),
    ...(row.finished_at ? { timestamp_finish: row.finished_at } : {}),
    ...traceStepErrorFields(row, status, finishReason),
  };
}

function thinkingStepMetadata(
  attrs: Record<string, unknown> | undefined,
  responseMeta: Record<string, unknown> | undefined,
): Record<string, unknown> | undefined {
  const nestedMeta = record(responseMeta?.['metadata']) ?? record(attrs?.['metadata']);
  const metadata: Record<string, unknown> = { ...nestedMeta };
  if (attrs) {
    for (const key of THINKING_PIPELINE_META_KEYS) {
      if (metadata[key] === undefined && attrs[key] !== undefined) metadata[key] = attrs[key];
    }
  }
  return Object.keys(metadata).length > 0 ? metadata : undefined;
}

function thinkingMessageEnvelope(
  rowId: string,
  attrs: Record<string, unknown> | undefined,
  rowModelName?: string | null,
): NonNullable<ThinkingStepWire['message']> {
  const responseMeta = record(attrs?.['response_metadata']);
  const modelName = text(responseMeta?.['model_name']) ?? text(attrs?.['model_name']) ?? text(rowModelName);
  const toolName = text(responseMeta?.['tool_name']);
  const metadata = thinkingStepMetadata(attrs, responseMeta);
  return {
    id: `trace-${String(rowId)}`,
    response_metadata: {
      ...(modelName === undefined ? {} : { model_name: modelName }),
      ...(toolName === undefined ? {} : { tool_name: toolName }),
      ...(metadata === undefined ? {} : { metadata }),
    },
  };
}

function optionalBoolean(attrs: Record<string, unknown>, key: string): { readonly has_thinking?: boolean } {
  const value = attrs[key];
  return typeof value === 'boolean' ? { has_thinking: value } : {};
}

/** One `thinking_step` row as the wire entry `buildToolActions` consumes. */
function toThinkingStep(row: TraceStepRow): ThinkingStepWire {
  const attrs = record(row.attrs) ?? {};
  const path = attrs['parent_agent_path'];
  const status = text(attrs['status']);
  const parentName = text(row.parent_agent_name);
  const parentCallId = text(row.parent_agent_call_id);
  return {
    trace_step_id: row.id,
    trace_message_group_id: row.message_group_id,
    ...optionalBoolean(attrs, 'has_thinking'),
    ...(parentName ? { parent_agent_name: parentName } : {}),
    ...(parentCallId ? { parent_agent_call_id: parentCallId } : {}),
    ...(path === undefined ? {} : { parent_agent_path: path }),
    ...(row.started_at ? { timestamp_start: row.started_at } : {}),
    ...(row.finished_at ? { timestamp_finish: row.finished_at } : {}),
    ...(row.is_error === true ? { is_error: true } : {}),
    ...(status === undefined ? {} : { status }),
    message: thinkingMessageEnvelope(row.id, attrs, row.model_name),
  };
}

function isThinkingRow(value: unknown): value is TraceStepRow {
  const row = record(value);
  return row?.['kind'] === 'thinking_step'
    && idOrNone(row['id']) !== undefined
    && idOrNone(row['message_group_id']) !== undefined;
}

/**
 * All `thinking_step` rows (both coordinator and sub-agent / Parallel members)
 * out of the light rows the message reader attaches to each message group
 * (`persisted_trace`). Deduplicated by `trace_step_id` against steps already
 * hydrated by `useConversationTraceSteps` so neither source duplicates rows.
 */
function persistedThinkingSteps(persistedTrace: unknown): ThinkingStepWire[] {
  const steps = record(persistedTrace)?.['steps'];
  return Array.isArray(steps) ? steps.filter(isThinkingRow).map(toThinkingStep) : [];
}

/** A message group's listed steps plus any missing persisted thinking steps; unchanged when there are none. */
export function withMemberThinkingSteps(
  persisted: PersistedTraceSteps | undefined,
  persistedTrace: unknown,
): PersistedTraceSteps | undefined {
  const thinking = persistedThinkingSteps(persistedTrace);
  if (thinking.length === 0) return persisted;
  const existingIds = new Set(
    (persisted?.thinkingSteps ?? [])
      .map((step) => step.trace_step_id)
      .filter((id): id is string => id !== undefined),
  );
  const missing: ThinkingStepWire[] = [];
  for (const step of thinking) {
    if (step.trace_step_id !== undefined) {
      if (existingIds.has(step.trace_step_id)) continue;
      existingIds.add(step.trace_step_id);
    }
    missing.push(step);
  }
  if (missing.length === 0) return persisted;
  return {
    toolCalls: persisted?.toolCalls ?? [],
    thinkingSteps: [...(persisted?.thinkingSteps ?? []), ...missing],
  };
}

/** Both step kinds of one message group, as `resolveAssistantToolInputs` takes them. */
export interface PersistedTraceSteps {
  readonly toolCalls: readonly ToolCallStepWire[];
  readonly thinkingSteps: readonly ThinkingStepWire[];
}

/**
 * Group a conversation's trace rows by their message group, keyed by the
 * group id as a STRING: `MessageGroupWire.id` is `string | number` on the wire
 * (both spellings are produced — see its own doc), so the key is normalised
 * once here rather than at every lookup.
 */
export function groupTraceStepsByMessageGroup(
  rows: readonly TraceStepRow[],
): ReadonlyMap<string, PersistedTraceSteps> {
  const grouped = new Map<string, { toolCalls: ToolCallStepWire[]; thinkingSteps: ThinkingStepWire[] }>();
  for (const row of rows) {
    if (row.kind !== 'tool_call' && row.kind !== 'thinking_step') continue;
    const key = String(row.message_group_id);
    let steps = grouped.get(key);
    if (steps === undefined) {
      steps = { toolCalls: [], thinkingSteps: [] };
      grouped.set(key, steps);
    }
    if (row.kind === 'tool_call') steps.toolCalls.push(toToolCallStep(row));
    else steps.thinkingSteps.push(toThinkingStep(row));
  }
  return grouped;
}
