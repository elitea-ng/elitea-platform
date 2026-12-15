import { ToolActionStatus, TOOL_ACTION_TYPES } from '@/shared/lib/chat';

import { extractPartialTraceEntries } from './chatStreamPartialTrace';
import { normalizeExecutionHierarchy } from './executionHierarchy';
import { findTarget, findToolAction, replaceAt, toolMetadata, type ChatStreamContext, type ToolAction } from './chatStreamShared';
import { SocketMessageType, type ChatStreamFrame } from './chatStreamFrame';
import type { ChatMessage } from './convertMessagesToChatHistory.types';
import {
  defineSafeProp,
  isInternalStateKey,
  ownProp,
  parseBoundedJsonRecord,
  readPipelineStatePayload,
  type PipelineStateMeta,
} from './pipelineStateView';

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
  const nextState: Record<string, unknown> = {};
  if (prevState) {
    for (const k of Object.keys(prevState)) defineSafeProp(nextState, k, prevState[k]);
  }
  const nextWriters: Record<string, string> = {};
  if (prevWriters) {
    for (const k of Object.keys(prevWriters)) defineSafeProp(nextWriters, k, prevWriters[k]);
  }
  if (incomingWriters) {
    for (const k of Object.keys(incomingWriters)) defineSafeProp(nextWriters, k, incomingWriters[k]);
  }
  const changedKeys: string[] = [];
  for (const key of Object.keys(incoming)) {
    const val = incoming[key];
    defineSafeProp(nextState, key, val);
    const prevHas = prevState !== undefined && Object.hasOwn(prevState, key);
    const changed = !prevHas || stableJson(ownProp(prevState, key)) !== stableJson(val);
    if (changed) {
      changedKeys.push(key);
      if (writerName && (!incomingWriters || !Object.hasOwn(incomingWriters, key))) {
        defineSafeProp(nextWriters, key, writerName);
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

function actionNodeName(action: ToolAction): string {
  const pn = asRecord(action.toolMeta?.['pipeline_node_v1']);
  return (
    textValue(pn?.['node_id']) ||
    textValue(action.toolMeta?.['langgraph_node']) ||
    textValue(action.toolMeta?.['original_name']) ||
    textValue(action['name'])
  );
}

function hasExistingPipelineNodeRow(
  actions: readonly ToolAction[],
  nodeName: string,
  scopeKey: string | undefined,
): boolean {
  return actions.some((action) => {
    const actionScope = scopeKeyOf(normalizeExecutionHierarchy(action.toolMeta, action));
    if (actionScope !== scopeKey) return false;
    if (actionNodeName(action) !== nodeName) return false;
    return Boolean(action.toolMeta?.['pipeline_node_v1']) || textValue(action.toolMeta?.['node_type']) === 'state_modifier';
  });
}

function pruneDuplicateEdgeRows(actions: readonly ToolAction[], frameMeta: Record<string, unknown>, scopeKey: string | undefined): readonly ToolAction[] | undefined {
  const pn = asRecord(frameMeta['pipeline_node_v1']);
  if (!pn) return undefined;
  const nodeName = textValue(pn['node_id']) || textValue(frameMeta['langgraph_node']) || textValue(frameMeta['original_name']);
  if (!nodeName) return undefined;
  const next = actions.filter((action) => {
    const id = typeof action.id === 'string' ? action.id : '';
    if (!id.startsWith('edge-')) return true;
    const actionScope = scopeKeyOf(normalizeExecutionHierarchy(action.toolMeta, action));
    return !(actionScope === scopeKey && actionNodeName(action) === nodeName);
  });
  return next.length === actions.length ? undefined : next;
}

function mergeStateMeta(prev: PipelineStateMeta | undefined, next: PipelineStateMeta | undefined): PipelineStateMeta | undefined {
  if (!prev && !next) return undefined;
  return { ...prev, ...next };
}

function hasLivePipelineSignal(rm: Record<string, unknown> | undefined, meta: Record<string, unknown>): boolean {
  if (rm?.['is_pipeline'] === true || meta['is_pipeline'] === true) return true;
  if (meta['node_type'] === 'pipeline_state' || rm?.['node_type'] === 'pipeline_state') return true;
  if (meta['pipeline_node_v1'] !== undefined || meta['pipeline_state_v1'] !== undefined || meta['fanout_summary_v1'] !== undefined || meta['code_lifecycle_v1'] !== undefined) {
    return true;
  }
  const appDetails = asRecord(rm?.['application_details']);
  const versionDetails = asRecord(appDetails?.['version_details']);
  return versionDetails?.['agent_type'] === 'pipeline';
}

function resolveAssembledOutputState(
  current: ChatMessage,
  rm: Record<string, unknown> | undefined,
): Readonly<Record<string, unknown>> | undefined {
  const direct = parseBoundedJsonRecord(rm?.['tool_output'] ?? rm?.['tool_outputs']);
  if (direct) return direct;
  const runId = textValue(rm?.['tool_run_id']) || textValue(rm?.['run_id']);
  if (!runId) return undefined;
  const action = findToolAction(current, runId);
  if (!action || action['toolOutputPartial'] === true) return undefined;
  return parseBoundedJsonRecord(action['toolOutputs'] ?? action['content']);
}

function mergeChildPipelineState(
  baseChildMap: ChatMessage['childPipelineStates'],
  scopeKey: string,
  incomingState: Readonly<Record<string, unknown>>,
  writerName: string,
  incomingWriters?: Readonly<Record<string, string>>,
  incomingMeta?: PipelineStateMeta,
): NonNullable<ChatMessage['childPipelineStates']> {
  const prevChild = ownProp(baseChildMap as Readonly<Record<string, unknown>> | undefined, scopeKey) as {
    readonly state?: Readonly<Record<string, unknown>>;
    readonly writers?: Readonly<Record<string, string>>;
    readonly meta?: PipelineStateMeta;
  } | undefined;
  const merged = mergeStateWithWriters(prevChild?.state, prevChild?.writers, incomingState, writerName, incomingWriters);
  const mergedMeta = mergeStateMeta(prevChild?.meta, incomingMeta);
  const nextChildMap: Record<string, {
    readonly state: Readonly<Record<string, unknown>>;
    readonly writers: Readonly<Record<string, string>>;
    readonly meta?: PipelineStateMeta | undefined;
  }> = {};
  if (baseChildMap) {
    for (const k of Object.keys(baseChildMap)) defineSafeProp(nextChildMap, k, baseChildMap[k]);
  }
  defineSafeProp(nextChildMap, scopeKey, {
    state: merged.state,
    writers: merged.writers,
    ...(mergedMeta ? { meta: mergedMeta } : {}),
  });
  return nextChildMap;
}

function applyPipelineMetadataEntry(
  current: ChatMessage,
  patch: Partial<ChatMessage>,
  rm: Record<string, unknown> | undefined,
  meta: Record<string, unknown>,
): { readonly changed: boolean; readonly frameScopeKey: string | undefined } {
  let changed = false;
  const frameHierarchy = normalizeExecutionHierarchy(meta, rm);
  const frameScopeKey = scopeKeyOf(frameHierarchy);

  if (!frameScopeKey && !(patch.isPipeline ?? current.isPipeline) && hasLivePipelineSignal(rm, meta)) {
    Object.assign(patch, { isPipeline: true });
    changed = true;
  }

  const rawPipelineState = rm?.['pipeline_state_v1'] ?? meta['pipeline_state_v1'];
  const parsedEnvelope = rawPipelineState !== undefined ? readPipelineStatePayload(rawPipelineState) : undefined;
  const isPipelineStateNode = meta['node_type'] === 'pipeline_state' || rm?.['node_type'] === 'pipeline_state';
  const liveOutputState = isPipelineStateNode ? resolveAssembledOutputState(current, rm) : undefined;
  const incomingState = liveOutputState ?? parsedEnvelope?.state;

  if (!frameScopeKey) {
    if (parsedEnvelope?.meta) {
      const mergedMeta = mergeStateMeta(patch.pipelineStateMeta ?? current.pipelineStateMeta, parsedEnvelope.meta);
      if (mergedMeta) {
        Object.assign(patch, { pipelineStateMeta: mergedMeta });
        changed = true;
      }
    }
    if (incomingState || parsedEnvelope?.writers) {
      const merged = mergeStateWithWriters(
        patch.pipelineState ?? current.pipelineState,
        patch.pipelineStateWriters ?? current.pipelineStateWriters,
        incomingState ?? {},
        '',
        parsedEnvelope?.writers,
      );
      Object.assign(patch, { pipelineState: merged.state, pipelineStateWriters: merged.writers });
      changed = true;
    }
  } else if (incomingState || parsedEnvelope?.writers || parsedEnvelope?.meta) {
    const writerName = textValue(rm?.['langgraph_node']) || textValue(meta['langgraph_node']) || textValue(meta['original_name']);
    Object.assign(patch, {
      childPipelineStates: mergeChildPipelineState(
        patch.childPipelineStates ?? current.childPipelineStates,
        frameScopeKey,
        incomingState ?? {},
        writerName,
        parsedEnvelope?.writers,
        parsedEnvelope?.meta,
      ),
    });
    changed = true;
  }

  const currentActions = (patch.toolActions ?? current.toolActions) as readonly ToolAction[] | undefined;
  if (meta['pipeline_node_v1'] !== undefined && currentActions?.length) {
    const pruned = pruneDuplicateEdgeRows(currentActions, meta, frameScopeKey);
    if (pruned) {
      Object.assign(patch, { toolActions: pruned });
      changed = true;
    }
  }

  return { changed, frameScopeKey };
}

/**
 * Captures `agent_on_transitional_edge` state snapshots, deduplicated live
 * `StateModifier` timeline steps, `pipeline_state` `tool_output` JSON maps,
 * and `is_pipeline` signals on the active assistant message.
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

  const rm = asRecord(frame.response_metadata);
  const patch: Partial<ChatMessage> = {};
  let changed = false;

  if (type === 'partial_message') {
    const entries = extractPartialTraceEntries(rm);
    for (const { runId, entry, meta } of entries) {
      const entryRm = runId ? { ...entry, tool_run_id: runId } : entry;
      if (applyPipelineMetadataEntry(current, patch, entryRm, meta).changed) changed = true;
    }
    return changed ? replaceAt(history, index, patch) : history;
  }

  const meta = toolMetadata(frame);
  const applied = applyPipelineMetadataEntry(current, patch, rm, meta);
  changed = applied.changed;
  const frameScopeKey = applied.frameScopeKey;

  if (type === SocketMessageType.AgentOnTransitionalEdge) {
    const edgeState = asRecord(rm?.['state']);
    if (!edgeState) return changed ? replaceAt(history, index, patch) : history;

    const nodeName = textValue(rm?.['langgraph_node']) || textValue(meta['langgraph_node']) || textValue(meta['original_name']);
    const nextStep = textValue(rm?.['next_step']);

    if (!frameScopeKey) {
      const merged = mergeStateWithWriters(patch.pipelineState ?? current.pipelineState, patch.pipelineStateWriters ?? current.pipelineStateWriters, edgeState, nodeName);
      Object.assign(patch, { isPipeline: true, pipelineState: merged.state, pipelineStateWriters: merged.writers });
      changed = true;

      const actions = ((patch.toolActions ?? current.toolActions) ?? []) as readonly ToolAction[];
      if (!isLegacyDefaultNode(nodeName) && nextStep && !hasExistingPipelineNodeRow(actions, nodeName, undefined)) {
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
            pipeline_node_v1: { node_type: 'state_modifier', node_id: nodeName, next_step: nextStep, ...(delta ? { state_delta: delta } : {}) },
          },
        };
        Object.assign(patch, { toolActions: [...actions, edgeAction] });
      }
    } else {
      Object.assign(patch, {
        childPipelineStates: mergeChildPipelineState(
          patch.childPipelineStates ?? current.childPipelineStates,
          frameScopeKey,
          edgeState,
          nodeName,
        ),
      });
      changed = true;
    }
  }

  return changed ? replaceAt(history, index, patch) : history;
}
