import { ToolActionStatus, TOOL_ACTION_TYPES } from '@/shared/lib/chat';

import { normalizeExecutionHierarchy } from './executionHierarchy';
import { findTarget, replaceAt, toolMetadata, type ChatStreamContext, type ToolAction } from './chatStreamShared';
import { SocketMessageType, type ChatStreamFrame } from './chatStreamFrame';
import type { ChatMessage } from './convertMessagesToChatHistory.types';
import { isInternalStateKey, readPipelineStatePayload } from './pipelineStateView';

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function textValue(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function stableJson(value: unknown): string {
  try {
    return JSON.stringify(value) ?? '';
  } catch {
    return '';
  }
}

function mergeStateWithWriters(
  prevState: Readonly<Record<string, unknown>> | undefined,
  prevWriters: Readonly<Record<string, string>> | undefined,
  incoming: Readonly<Record<string, unknown>>,
  writerName: string,
  incomingWriters?: Readonly<Record<string, string>>,
): {
  readonly state: Readonly<Record<string, unknown>>;
  readonly writers: Readonly<Record<string, string>>;
  readonly changedKeys: readonly string[];
} {
  const nextState: Record<string, unknown> = { ...prevState, ...incoming };
  const nextWriters: Record<string, string> = { ...prevWriters, ...incomingWriters };
  const changedKeys: string[] = [];
  for (const [key, val] of Object.entries(incoming)) {
    const prevHas = prevState !== undefined && Object.hasOwn(prevState, key);
    const changed = !prevHas || stableJson(prevState[key]) !== stableJson(val);
    if (changed) {
      changedKeys.push(key);
      if (writerName && !incomingWriters?.[key]) {
        nextWriters[key] = writerName;
      }
    }
  }
  return { state: nextState, writers: nextWriters, changedKeys };
}

function buildStateDeltaLabel(changedKeys: readonly string[]): string | undefined {
  const visible = changedKeys.filter((k) => !isInternalStateKey(k));
  if (visible.length === 0) return undefined;
  return `+${visible.length} ${visible.length === 1 ? 'key' : 'keys'}`;
}

function isLegacyDefaultNode(nodeName: string): boolean {
  return nodeName === '' || nodeName === 'StateDefaultNode' || nodeName === 'agent';
}

function scopeKeyOf(hierarchy: ReturnType<typeof normalizeExecutionHierarchy>): string | undefined {
  if (hierarchy.parent_agent_path.length > 0) {
    return JSON.stringify(hierarchy.parent_agent_path.map(({ name, call_id }) => [name, call_id]));
  }
  return hierarchy.parent_agent_call_id || hierarchy.parent_agent_name || undefined;
}

function shouldCreateStateModifierAction(
  actions: readonly ToolAction[],
  nodeName: string,
  nextStep: string,
  scopeKey: string | undefined,
): boolean {
  if (isLegacyDefaultNode(nodeName) || !nextStep) return false;
  const last = actions.at(-1);
  if (!last) return true;
  const lastNode = textValue(last.toolMeta?.['langgraph_node']) || textValue(last['name']);
  const lastScope = scopeKeyOf(normalizeExecutionHierarchy(last.toolMeta, last));
  const lastNodeType = textValue(last.toolMeta?.['node_type']);
  return !(lastNode === nodeName && lastScope === scopeKey && lastNodeType === 'state_modifier');
}

/**
 * Captures `agent_on_transitional_edge` state snapshots, live `StateModifier`
 * timeline steps, and `pipeline_state_v1` / `is_pipeline` metadata on the active
 * assistant message. Leaves frames without pipeline/state payloads untouched so
 * legacy state-inert graph frame guarantees remain intact.
 */
export function applyPipelineFrame(
  history: readonly ChatMessage[],
  frame: ChatStreamFrame,
  context: ChatStreamContext,
): readonly ChatMessage[] {
  const type = frame.type;
  if (!type) return history;
  const index = findTarget(history, frame);
  if (index === -1) return history;
  const current = history[index];
  if (!current || current.role === 'user') return history;

  const rm = frame.response_metadata;
  const meta = toolMetadata(frame);
  const patch: Partial<ChatMessage> = {};
  let changed = false;

  if (rm?.['is_pipeline'] === true || meta['is_pipeline'] === true) {
    if (!current.isPipeline) {
      Object.assign(patch, { isPipeline: true });
      changed = true;
    }
  }

  const rawPipelineState = rm?.['pipeline_state_v1'] ?? meta['pipeline_state_v1'];
  const parsedPipelineState = rawPipelineState !== undefined ? readPipelineStatePayload(rawPipelineState) : undefined;
  if (parsedPipelineState) {
    const merged = mergeStateWithWriters(
      current.pipelineState,
      current.pipelineStateWriters,
      parsedPipelineState.state,
      '',
      parsedPipelineState.writers,
    );
    Object.assign(patch, { pipelineState: merged.state, pipelineStateWriters: merged.writers });
    changed = true;
  }

  if (type === SocketMessageType.AgentOnTransitionalEdge) {
    const edgeState = asRecord(rm?.['state']);
    if (!edgeState) return changed ? replaceAt(history, index, patch) : history;

    const hierarchy = normalizeExecutionHierarchy(meta, rm);
    const scopeKey = scopeKeyOf(hierarchy);
    const nodeName = textValue(rm?.['langgraph_node']) || textValue(meta['langgraph_node']) || textValue(meta['original_name']);
    const nextStep = textValue(rm?.['next_step']);

    if (!scopeKey) {
      const merged = mergeStateWithWriters(
        patch.pipelineState ?? current.pipelineState,
        patch.pipelineStateWriters ?? current.pipelineStateWriters,
        edgeState,
        nodeName,
      );
      Object.assign(patch, { isPipeline: true, pipelineState: merged.state, pipelineStateWriters: merged.writers });
      changed = true;

      const actions = (current.toolActions ?? []) as readonly ToolAction[];
      if (shouldCreateStateModifierAction(actions, nodeName, nextStep, undefined)) {
        const delta = buildStateDeltaLabel(merged.changedKeys);
        const at = typeof frame.created_at === 'string' ? frame.created_at : (context.now?.() ?? new Date().toISOString());
        const edgeAction: ToolAction = {
          id: `edge-${nodeName}-${actions.length}`,
          type: TOOL_ACTION_TYPES.Tool,
          name: nodeName,
          original_name: nodeName,
          status: ToolActionStatus.complete,
          toolInputs: {},
          toolOutputs: { next_step: nextStep, changed_keys: merged.changedKeys },
          created_at: at,
          ended_at: at,
          timestamp: at,
          toolMeta: {
            ...meta,
            node_type: 'state_modifier',
            langgraph_node: nodeName,
            original_name: nodeName,
            next_step: nextStep,
            ...(delta ? { state_delta: delta } : {}),
            pipeline_node_v1: {
              node_type: 'state_modifier',
              node_id: nodeName,
              next_step: nextStep,
              ...(delta ? { state_delta: delta } : {}),
            },
          },
        };
        Object.assign(patch, { toolActions: [...actions, edgeAction] });
      }
    } else {
      const prevChild = current.childPipelineStates?.[scopeKey];
      const merged = mergeStateWithWriters(prevChild?.state, prevChild?.writers, edgeState, nodeName);
      Object.assign(patch, {
        childPipelineStates: {
          ...current.childPipelineStates,
          [scopeKey]: { state: merged.state, writers: merged.writers },
        },
      });
      changed = true;
    }
  }

  return changed ? replaceAt(history, index, patch) : history;
}
