import { ToolActionStatus } from '@/shared/lib/chat';
import { convertJsonToString } from '@/shared/lib/json';

import { normalizeExecutionHierarchy } from './executionHierarchy';
import {
  findToolAction,
  replaceAt,
  replaceToolAction,
  toolMetadata,
  type ToolAction,
} from './chatStreamShared';
import { ownProp } from './pipelineStateView';

import type { ChatMessage } from './convertMessagesToChatHistory';
import type { ChatStreamFrame } from './chatStreamFrame';

const STRUCTURED_TRACE_KEYS = [
  'fanout_summary_v1',
  'pipeline_state_v1',
  'code_result_v1',
  'pipeline_node_v1',
] as const;

export interface PartialTraceEntry {
  readonly runId: string;
  readonly entry: Record<string, unknown>;
  readonly meta: Record<string, unknown>;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function textValue(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function entryMetadata(entry: Record<string, unknown>): Record<string, unknown> {
  const toolMeta = asRecord(entry['tool_meta']);
  return {
    ...asRecord(entry['metadata']),
    ...asRecord(toolMeta?.['metadata']),
  };
}

function hasStructuredTraceUpdate(
  meta: Record<string, unknown>,
  entry: Record<string, unknown>,
): boolean {
  if (meta['node_type'] === 'pipeline_state' || entry['node_type'] === 'pipeline_state') return true;
  for (const key of STRUCTURED_TRACE_KEYS) {
    if (ownProp(meta, key) !== undefined || ownProp(entry, key) !== undefined) return true;
  }
  return false;
}

/**
 * Extracts structured trace entries (`fanout_summary_v1`, `pipeline_state_v1`,
 * `code_result_v1`, `pipeline_node_v1`) from a `partial_message` frame while
 * leaving ordinary non-trace `partial_message` frames untouched.
 */
export function extractPartialTraceEntries(
  rm: Record<string, unknown> | undefined,
): readonly PartialTraceEntry[] {
  if (!rm) return [];
  const entries: PartialTraceEntry[] = [];
  const toolCalls = rm['tool_calls'];
  if (Array.isArray(toolCalls)) {
    for (const raw of toolCalls) {
      const entry = asRecord(raw);
      if (!entry) continue;
      const meta = entryMetadata(entry);
      if (!hasStructuredTraceUpdate(meta, entry)) continue;
      const runId = textValue(entry['tool_run_id']) || textValue(entry['run_id']);
      if (runId) entries.push({ runId, entry, meta });
    }
  } else {
    const map = asRecord(toolCalls);
    if (map) {
      for (const key of Object.keys(map)) {
        const entry = asRecord(ownProp(map, key));
        if (!entry) continue;
        const meta = entryMetadata(entry);
        if (!hasStructuredTraceUpdate(meta, entry)) continue;
        const runId = textValue(entry['tool_run_id']) || textValue(entry['run_id']) || key;
        if (runId) entries.push({ runId, entry, meta });
      }
    }
  }

  const topMeta = entryMetadata(rm);
  if (hasStructuredTraceUpdate(topMeta, rm)) {
    const topRunId = textValue(rm['tool_run_id']) || textValue(rm['run_id']);
    entries.push({ runId: topRunId, entry: rm, meta: topMeta });
  }
  return entries;
}

function resolvePartialOutputs(previous: unknown, entry: Record<string, unknown>): unknown {
  const output = entry['tool_output'];
  if (typeof output === 'string') {
    return output !== '' ? convertJsonToString(output, true) : previous;
  }
  if (typeof output === 'object' && output !== null) {
    return { ...((typeof previous === 'object' && previous !== null ? previous : {}) as object), ...output };
  }
  if (entry['tool_outputs'] !== undefined && entry['tool_outputs'] !== null) {
    return entry['tool_outputs'];
  }
  return previous;
}

/**
 * Applies mid-stream structured trace snapshots from `partial_message` frames
 * onto `toolActions` so `fanout_summary_v1` counters, `pipeline_node_v1`, and
 * `code_result_v1` update live before terminal `agent_tool_end`.
 */
export function reducePartialTraceFrame(
  history: readonly ChatMessage[],
  frame: ChatStreamFrame,
  index: number,
  createToolAction: (frame: ChatStreamFrame, runId: string) => ToolAction,
): readonly ChatMessage[] {
  if (index === -1) return history;
  const current = history[index];
  if (!current) return history;
  const rm = asRecord(frame.response_metadata);
  const entries = extractPartialTraceEntries(rm).filter((item) => item.runId !== '');
  if (entries.length === 0) return history;

  let nextMessage = current;
  for (const { runId, entry } of entries) {
    const syntheticFrame: ChatStreamFrame = {
      ...frame,
      response_metadata: { ...entry, tool_run_id: runId } as ChatStreamFrame['response_metadata'],
    };
    const existing = findToolAction(nextMessage, runId);
    if (!existing) {
      nextMessage = {
        ...nextMessage,
        toolActions: [...((nextMessage.toolActions ?? []) as readonly ToolAction[]), createToolAction(syntheticFrame, runId)],
      };
    }
    const metadata = toolMetadata(syntheticFrame);
    const codeResult = asRecord(ownProp(metadata, 'code_result_v1'));
    const isError =
      entry['is_error'] === true ||
      entry['finish_reason'] === 'error' ||
      (entry['error'] !== undefined && entry['error'] !== null && entry['error'] !== '') ||
      codeResult?.['status'] === 'failed';
    const hasFinished =
      (typeof entry['finish_reason'] === 'string' && entry['finish_reason'] !== '') ||
      (typeof entry['timestamp_finish'] === 'string' && entry['timestamp_finish'] !== '');

    nextMessage = {
      ...nextMessage,
      toolActions: replaceToolAction(nextMessage, runId, (action) => {
        const hierarchy = normalizeExecutionHierarchy(metadata, action, action.toolMeta);
        const status =
          action.status === ToolActionStatus.actionRequired
            ? action.status
            : isError
              ? ToolActionStatus.error
              : hasFinished
                ? ToolActionStatus.complete
                : action.status || ToolActionStatus.processing;
        return {
          ...action,
          ...hierarchy,
          toolOutputs: resolvePartialOutputs(action['toolOutputs'], entry),
          status,
          ...(isError ? { isError: true } : {}),
          ...(hasFinished || isError
            ? { ended_at: entry['timestamp_finish'] ?? frame.created_at ?? action['ended_at'] }
            : {}),
          created_at: entry['timestamp_start'] ?? action['created_at'],
          toolMeta: { ...action.toolMeta, ...metadata, ...hierarchy },
        };
      }),
    };
  }
  return replaceAt(history, index, { toolActions: nextMessage.toolActions });
}
