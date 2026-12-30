import { PAUSE_FINISH_REASONS } from '@elitea/client-core/stream';
import { INVENTORY_SEARCH_TOOLKIT_TYPE } from '@elitea/client-core/wiki';
import { useQuery } from '@tanstack/react-query';

import { sessionApiClient, type ApiClient } from '@/api/client';
import type { components } from '@/api/generated/elitea.gen';
import { queryKeys } from '@/api/queries/keys';
import { capText, displayValue, providerFields, toolkitFields, waitOf, type ToolStep } from '@/features/chat/toolActivity';
import { parseObjectId, isObjectId, type ObjectId, requireId } from '@/api/ids';

/**
 * Tool history of a reloaded conversation (client contract 1.1):
 * listMessageTraces gives the light steps a resting chip draws, and
 * getMessageTrace one step's inputs and output, fetched only when the user
 * opens it. Nothing here is written to the offline store; the query cache
 * keeps it in memory and is wiped with the session.
 */

type TraceStep = components['schemas']['MessageTraceStep'];

/** At most this many message groups per list call (the server's limit). */
export const MAX_TRACE_GROUPS = 200;
export const TRACE_PAGE = 500;
/** A bound on the pages read for one list (TRACE_PAGE × this many tool calls). */
const MAX_TRACE_PAGES = 20;

const asRecord = (v: unknown): Record<string, unknown> | null =>
  v !== null && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null;
const asName = (v: unknown): string | null => (typeof v === 'string' && v.trim() !== '' ? v.trim().slice(0, 200) : null);
const time = (v: unknown): number | null => {
  if (typeof v !== 'string') return null;
  const ms = Date.parse(v);
  return Number.isFinite(ms) ? ms : null;
};

/** A persisted step as the chip and the detail sheet read it. */
export interface PersistedToolStep extends ToolStep {
  /** The trace step id, for getMessageTrace. */
  traceId: ObjectId;
  messageGroupId: ObjectId;
}

/** Whether a step was read from the server, so that its inputs and output are fetched on demand. */
export function isPersistedStep(step: ToolStep): step is PersistedToolStep {
  return isObjectId((step as Partial<PersistedToolStep>).traceId);
}

export function traceToStep(row: TraceStep): PersistedToolStep | null {
  const traceId = parseObjectId(row?.id);
  const messageGroupId = parseObjectId(row?.message_group_id);
  if (traceId === null || messageGroupId === null) return null;
  const attrs = asRecord(row.attrs) ?? {};
  const meta = asRecord(attrs.metadata) ?? {};
  const toolMeta = asRecord(attrs.tool_meta) ?? {};
  const chunks = asRecord(attrs.tool_output_chunks);
  const endedAt = time(row.finished_at);
  // Contract 1.2: a call that paused for the user is stored with a pause
  // reason and is not an error. An unknown reason is read by `is_error`.
  const pause = asRecord(attrs.pause);
  const paused = !row.is_error && ((typeof row.finish_reason === 'string' && PAUSE_FINISH_REASONS.has(row.finish_reason)) || pause !== null);
  return {
    id: `trace-${traceId}`,
    traceId,
    messageGroupId,
    name: asName(row.tool_name) ?? asName(toolMeta.name) ?? 'tool',
    displayName: asName(meta.display_name) ?? asName(toolMeta.display_name),
    toolkit: asName(meta.toolkit_name),
    ...toolkitFields(meta),
    parentAgent: asName(row.parent_agent_name) ?? asName(meta.parent_agent_name),
    status: row.is_error ? 'error' : paused ? 'waiting' : endedAt !== null ? 'done' : 'running',
    ...(paused
      ? {
          waitingFor: waitOf(row.finish_reason, pause?.guardrail_type),
          pauseId: typeof pause?.interrupt_id === 'string' && pause.interrupt_id !== '' ? pause.interrupt_id : null,
        }
      : {}),
    startedAt: time(row.started_at),
    endedAt,
    inputs: null,
    inputsTruncated: false,
    output: null,
    outputTruncated: false,
    // A chunked output whose reassembly did not complete.
    partial: chunks !== null && chunks.complete === false,
    error: null,
    chunks: null,
  };
}

/** The available-or-not outcome of a 1.1 read against any server. */
function unavailable(status: number): boolean {
  return status === 404 || status === 403 || status === 501;
}

/**
 * The tool calls of the given message groups, grouped by group id, in start
 * order. Null when the server does not offer traces (an older server, or no
 * permission): the thread then shows no tool row for persisted answers.
 */
export async function fetchMessageTraces(
  projectId: ObjectId,
  conversationId: ObjectId,
  groupIds: readonly ObjectId[],
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
): Promise<Map<ObjectId, PersistedToolStep[]> | null> {
  const ids = [...new Set(groupIds.filter(isObjectId))].slice(-MAX_TRACE_GROUPS);
  const out = new Map<ObjectId, PersistedToolStep[]>();
  if (ids.length === 0) return out;
  // Rows come oldest first, so a single page would drop the NEWEST answers'
  // calls: read pages until a short one.
  for (let page = 0; page < MAX_TRACE_PAGES; page++) {
    const { data, response } = await client.GET('/elitea_core/message_traces/prompt_lib/{project_id}/{conversation_id}', {
      params: {
        path: { project_id: projectId, conversation_id: conversationId },
        query: { kind: 'tool_call', message_group_ids: ids.join(','), limit: TRACE_PAGE, offset: page * TRACE_PAGE },
      },
      signal,
    });
    if (!response.ok) {
      if (unavailable(response.status)) return page === 0 ? null : out;
      throw new Error(`message traces: HTTP ${response.status}`);
    }
    const rows = Array.isArray(data?.rows) ? data.rows : [];
    for (const row of rows) {
      if (row?.kind !== 'tool_call') continue;
      const step = traceToStep(row);
      if (!step) continue;
      const list = out.get(step.messageGroupId) ?? [];
      list.push(step);
      out.set(step.messageGroupId, list);
    }
    if (rows.length < TRACE_PAGE) break;
  }
  // The sort is stable: steps that started together keep the order the server sent.
  for (const list of out.values()) list.sort((a, b) => (a.startedAt ?? 0) - (b.startedAt ?? 0));
  return out;
}

export interface TraceDetail {
  inputs: string | null;
  inputsTruncated: boolean;
  output: string | null;
  outputTruncated: boolean;
}

/** One step's inputs and output, capped like a live step's. */
export async function fetchMessageTraceDetail(
  projectId: ObjectId,
  stepId: ObjectId,
  messageGroupId: ObjectId,
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
): Promise<TraceDetail | null> {
  const { data, response } = await client.GET('/elitea_core/message_trace/prompt_lib/{project_id}/{step_id}', {
    params: { path: { project_id: projectId, step_id: stepId }, query: { message_group_id: messageGroupId } },
    signal,
  });
  if (!response.ok) {
    if (unavailable(response.status)) return null;
    throw new Error(`message trace: HTTP ${response.status}`);
  }
  const inputs = displayValue(data?.tool_inputs);
  const output = displayValue(data?.tool_output);
  const cappedIn = inputs === null ? null : capText(inputs);
  const cappedOut = output === null ? null : capText(output);
  return {
    inputs: cappedIn?.text ?? null,
    inputsTruncated: cappedIn?.truncated ?? false,
    output: cappedOut?.text ?? null,
    outputTruncated: cappedOut?.truncated ?? false,
  };
}

export function useMessageTraces(
  projectId: ObjectId | null,
  conversationId: ObjectId | null,
  groupIds: readonly ObjectId[],
  enabled: boolean,
) {
  const key = groupIds.join(',');
  return useQuery({
    queryKey: [...queryKeys.traces(projectId), conversationId, key],
    enabled: enabled && projectId !== null && conversationId !== null && groupIds.length > 0,
    staleTime: 60_000,
    retry: false,
    queryFn: ({ signal }) => fetchMessageTraces(requireId(projectId), requireId(conversationId), groupIds, sessionApiClient(), signal),
  });
}

export function useMessageTraceDetail(projectId: ObjectId | null, step: Pick<PersistedToolStep, 'traceId' | 'messageGroupId'> | null) {
  return useQuery({
    queryKey: [...queryKeys.projectRoot(projectId), 'trace', step?.traceId ?? null],
    enabled: projectId !== null && step !== null,
    // Tool I/O is kept no longer than it is looked at.
    gcTime: 30_000,
    retry: false,
    queryFn: ({ signal }) =>
      fetchMessageTraceDetail(requireId(projectId), step!.traceId, step!.messageGroupId, sessionApiClient(), signal),
  });
}

/** The most `inventory_search` calls of one answer whose cited entities are read. */
const MAX_CITATION_STEPS = 4;

/**
 * The Inventory entities a stored answer's `inventory_search` calls cited
 * (#4016): their outputs are not in the step list, so each is read once with
 * getMessageTrace and only the entity names are kept (never the output).
 */
export async function fetchCitedEntities(
  projectId: ObjectId,
  steps: readonly Pick<PersistedToolStep, 'traceId' | 'messageGroupId' | 'toolkitType'>[],
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
): Promise<{ toolkitId: string; name: string }[]> {
  const out: { toolkitId: string; name: string }[] = [];
  for (const step of steps.filter((s) => s.toolkitType === INVENTORY_SEARCH_TOOLKIT_TYPE).slice(0, MAX_CITATION_STEPS)) {
    const { data, response } = await client.GET('/elitea_core/message_trace/prompt_lib/{project_id}/{step_id}', {
      params: { path: { project_id: projectId, step_id: step.traceId }, query: { message_group_id: step.messageGroupId } },
      signal,
    });
    if (!response.ok) continue;
    const found = providerFields(displayValue(data?.tool_output));
    for (const name of found.citedEntities ?? []) {
      if (found.toolkitId !== undefined && !out.some((entry) => entry.toolkitId === found.toolkitId && entry.name === name)) out.push({ toolkitId: found.toolkitId, name });
    }
  }
  return out;
}

export function useCitedEntities(projectId: ObjectId | null, steps: readonly PersistedToolStep[], enabled: boolean) {
  const inventory = steps.filter((step) => step.toolkitType === INVENTORY_SEARCH_TOOLKIT_TYPE);
  return useQuery({
    queryKey: [...queryKeys.projectRoot(projectId), 'cited-entities', inventory.map((step) => step.traceId).join(',')],
    enabled: enabled && projectId !== null && inventory.length > 0,
    staleTime: Infinity,
    retry: false,
    queryFn: ({ signal }) => fetchCitedEntities(requireId(projectId), inventory, sessionApiClient(), signal),
  });
}
