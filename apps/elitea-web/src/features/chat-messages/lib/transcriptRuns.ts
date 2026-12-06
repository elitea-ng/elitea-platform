import type { BlockedNotice, CloudSubAgentLane, SubAgentLaneStatus } from '@elitea/client-core/stream';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { convertJsonToString } from '@/shared/lib/json';

import { actionBlockedNotice } from './answerBlockedNotices';
import type { ChatMessage } from './convertMessagesToChatHistory.types';
import { getActionOwnerPath, getSubAgentInstanceKey, getSubAgentName } from './executionHierarchy';
import { formatActionsDuration, isOrchestratorPlumbingAction, isReasoningAction } from './stepCategory';
import { partitionActionsIntoBlocks, type SubAgentGroupable } from './subAgentGrouping';

export type ExecutionRunStatus = 'running' | 'needs_you' | 'failed' | 'stopped' | 'completed';

export interface ExecutionRunStep {
  readonly id: string;
  readonly kind: 'thought' | 'tool' | 'child_call' | 'message_out';
  readonly name: string;
  readonly status: string;
  readonly isError?: boolean | undefined;
  readonly summaryText: string;
  readonly childRunId?: string | undefined;
  readonly toolInputs?: unknown;
  readonly toolOutputs?: unknown;
  readonly toolMeta?: Record<string, unknown> | undefined;
  readonly traceStepId?: number | undefined;
  readonly traceMessageGroupId?: number | undefined;
  readonly durationLabel?: string | undefined;
  /** A refused tool call's notice (ADR-0058 E6.3), shown on its row. */
  readonly blockedNotice?: BlockedNotice | undefined;
}

export interface ExecutionRunNode {
  readonly id: string;
  readonly parentId: string | null;
  readonly tier: number;
  readonly name: string;
  readonly kindLabel: string;
  readonly isTemporary: boolean;
  readonly dagCacheHit: boolean;
  readonly status: ExecutionRunStatus;
  readonly parallelGroup?: string | undefined;
  readonly model?: string | undefined;
  readonly duration: string;
  readonly startedAtMs?: number | undefined;
  readonly stepsCount: number;
  readonly tokensLabel?: string | undefined;
  readonly brief: string;
  readonly messageId: string;
  readonly guardrailsCount: number;
  readonly steerable: boolean;
  readonly steps: readonly ExecutionRunStep[];
}

export interface RunCounts {
  readonly running: number;
  readonly needsYou: number;
  readonly failed: number;
  readonly completed: number;
  readonly total: number;
}

function asDraft(action: SubAgentGroupable): ToolActionDraft {
  return action as unknown as ToolActionDraft;
}

function mapLaneStatus(status: SubAgentLaneStatus): ExecutionRunStatus {
  if (status === 'running') return 'running';
  if (status === 'failed') return 'failed';
  if (status === 'cancelled' || status === 'budget_exhausted') return 'stopped';
  return 'completed';
}

function laneStepFromItem(lane: CloudSubAgentLane, item: CloudSubAgentLane['items'][number], idx: number): ExecutionRunStep {
  if (item.type === 'tool') {
    const status = item.ok === undefined ? 'processing' : item.ok ? 'complete' : 'error';
    return {
      id: `${lane.agentId}-tool-${item.callId}-${idx}`,
      kind: 'tool',
      name: item.tool,
      status,
      isError: item.ok === false,
      summaryText: [item.argsSummary, item.summary].filter(Boolean).join(' → ') || item.tool,
      toolInputs: item.argsSummary,
      toolOutputs: item.summary,
    };
  }
  return {
    id: `${lane.agentId}-text-${idx}`,
    kind: 'thought',
    name: 'Thought',
    status: 'complete',
    summaryText: item.text,
  };
}

function collectCloudLanes(lanes: readonly CloudSubAgentLane[] | undefined, messageId: string, parentId: string | null, out: ExecutionRunNode[], msgStreaming: boolean): void {
  if (!lanes?.length) return;
  for (const lane of lanes) {
    const runId = `subagent:${lane.agentId}`;
    const steps: ExecutionRunStep[] = lane.items.map((item, idx) => laneStepFromItem(lane, item, idx));
    if (lane.result) {
      steps.push({
        id: `${lane.agentId}-result`,
        kind: 'message_out',
        name: 'Final report',
        status: 'complete',
        summaryText: lane.result,
        toolOutputs: lane.result,
      });
    }
    const tokens = (lane.inputTokens ?? 0) + (lane.outputTokens ?? 0);
    const childCount = lane.children?.length ?? 0;
    for (const child of lane.children ?? []) {
      steps.push({
        id: `${lane.agentId}-child-${child.agentId}`,
        kind: 'child_call',
        name: child.displayName ?? child.label ?? `Sub-agent ${child.ordinal}`,
        status: child.status === 'running' ? 'processing' : child.status === 'failed' ? 'error' : 'complete',
        summaryText: child.result ?? child.label ?? 'Spawned nested subagent.',
        childRunId: `subagent:${child.agentId}`,
      });
    }
    out.push({
      id: runId,
      parentId,
      tier: lane.depth ?? 1,
      name: lane.displayName ?? lane.label ?? `Sub-agent ${lane.ordinal}`,
      kindLabel: 'Subagent',
      isTemporary: true,
      dagCacheHit: false,
      status: mapLaneStatus(lane.status),
      parallelGroup: lanes.length > 1 ? `Parallel · ${lanes.length}` : undefined,
      duration: '',
      stepsCount: lane.steps ?? steps.length,
      tokensLabel: tokens > 0 ? `${tokens.toLocaleString()} tokens` : undefined,
      brief: lane.label ?? lane.displayName ?? 'Subagent task.',
      messageId,
      guardrailsCount: 0,
      steerable: msgStreaming && lane.status === 'running',
      steps,
    });
    if (childCount > 0) {
      collectCloudLanes(lane.children, messageId, runId, out, msgStreaming);
    }
  }
}

function pendingInterruptKeysForMessage(message: ChatMessage): Map<string, number> {
  const counts = new Map<string, number>();
  const rawList = Array.isArray(message.hitlInterrupts) && message.hitlInterrupts.length > 0
    ? message.hitlInterrupts
    : message.hitlInterrupt ? [message.hitlInterrupt] : [];
  for (const raw of rawList) {
    if (!raw || typeof raw !== 'object') continue;
    const item = raw as Record<string, unknown>;
    if (item['decided'] || item['hidden']) continue;
    const key = getSubAgentInstanceKey(item);
    if (key) counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  if (message.staticPause) {
    const proofs = message.staticPause.kind === 'tools' ? message.staticPause.inventory.pauses.map((p) => p.proof) : [message.staticPause.proof];
    for (const proof of proofs) {
      const dp = proof.descendant_path;
      const key = Array.isArray(dp) && dp.length > 0 ? getSubAgentInstanceKey({ parent_agent_path: dp }) : '__root__';
      if (key) counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  return counts;
}

function classifyRunKind(actions: readonly ToolActionDraft[]): { readonly kindLabel: string; readonly isTemporary: boolean } {
  for (const action of actions) {
    const toolkitType = action.toolMeta?.['toolkit_type'] ?? action.toolMeta?.['agent_type'];
    if (toolkitType === 'pipeline') return { kindLabel: 'Saved Pipeline', isTemporary: false };
    if (toolkitType === 'application') return { kindLabel: 'Saved Agent', isTemporary: false };
    const fanout = action.toolMeta?.['fanout_v1'] as Record<string, unknown> | undefined;
    if (fanout?.['kind'] === 'map') return { kindLabel: 'Map Worker', isTemporary: false };
    if (fanout?.['kind'] === 'parallel') return { kindLabel: 'Parallel Branch', isTemporary: false };
  }
  return { kindLabel: 'Subagent', isTemporary: false };
}

function extractStartedAtMs(drafts: readonly ToolActionDraft[]): number | undefined {
  let minStart = Infinity;
  for (const draft of drafts) {
    const raw = draft.created_at ?? draft.timestamp;
    if (typeof raw !== 'string' && typeof raw !== 'number') continue;
    const ms = new Date(raw).getTime();
    if (!Number.isNaN(ms)) minStart = Math.min(minStart, ms);
  }
  return minStart === Infinity ? undefined : minStart;
}

function buildRunSteps(actions: readonly ToolActionDraft[]): ExecutionRunStep[] {
  const steps: ExecutionRunStep[] = [];
  for (let i = 0; i < actions.length; i++) {
    const draft = actions[i]!;
    const key = draft.id || `${draft.type}-${i}`;
    if (isReasoningAction(draft)) {
      if (draft['hasThinking'] === false && !draft.isError && draft.status !== 'error') {
        continue;
      }
      const content = typeof draft.thinking === 'string' && draft.thinking.trim()
        ? draft.thinking
        : typeof draft.content === 'string'
          ? draft.content
          : '';
      steps.push({
        id: key,
        kind: 'thought',
        name: draft.name || 'Thought',
        status: draft.status,
        isError: Boolean(draft.isError || draft.status === 'error'),
        summaryText: content,
        traceStepId: draft.traceStepId,
        traceMessageGroupId: draft.traceMessageGroupId,
      });
      continue;
    }
    if (!isReasoningAction(draft) && isOrchestratorPlumbingAction(draft)) {
      continue;
    }
    const outputText = typeof draft.content === 'string' && draft.content
      ? draft.content
      : draft.toolOutputs !== undefined
        ? convertJsonToString(draft.toolOutputs)
        : '';
    steps.push({
      id: key,
      kind: 'tool',
      name: draft.name || draft.type || 'Tool',
      status: draft.status,
      isError: Boolean(draft.isError || draft.status === 'error'),
      summaryText: outputText,
      toolInputs: draft.toolInputs,
      toolOutputs: draft.toolOutputs ?? draft.content,
      toolMeta: draft.toolMeta,
      traceStepId: draft.traceStepId,
      traceMessageGroupId: draft.traceMessageGroupId,
      blockedNotice: actionBlockedNotice(draft),
    });
  }
  return steps;
}

function collectToolActionRuns(message: ChatMessage, out: ExecutionRunNode[], usedRunIds: Set<string>): void {
  const actions = message.toolActions ?? [];
  if (actions.length === 0) return;

  const blocks = partitionActionsIntoBlocks(actions, {
    deriveName: (action) => getSubAgentName(asDraft(action)),
    deriveInstanceKey: (action) => getSubAgentInstanceKey(asDraft(action)),
    classifyWrapper: (action, name) => {
      const draft = asDraft(action);
      const isInner = Boolean(draft.parent_agent_name || draft.toolMeta?.['parent_agent_name']);
      const isWrapper = draft.type === 'tool' && !isInner && (draft.name === name || draft.original_name === name);
      if (!isWrapper) return null;
      const deferred = Boolean(draft['hitlDeferred'] || draft.toolMeta?.['hitl_deferred']);
      return draft.status === 'error' && !deferred ? 'paused' : 'active';
    },
  });

  const pendingMap = pendingInterruptKeysForMessage(message);
  const subBlocks = blocks.filter((b): b is Extract<typeof b, { kind: 'sub' }> => b.kind === 'sub');
  const remappedIds = new Map<string, string>();
  for (const b of subBlocks) {
    const unique = usedRunIds.has(b.instanceKey) ? `${message.id}::${b.instanceKey}` : b.instanceKey;
    usedRunIds.add(unique);
    remappedIds.set(b.instanceKey, unique);
  }
  const seenIds = new Set(subBlocks.map((b) => remappedIds.get(b.instanceKey) ?? b.instanceKey));
  const msgStreaming = Boolean(message.isStreaming || message.isLoading);

  const builtNodes: ExecutionRunNode[] = subBlocks.map((block) => {
    const drafts = block.actions.map(asDraft);
    const ownerPath = getActionOwnerPath(drafts[0]);
    const tier = Math.max(1, ownerPath.length);
    const parentPath = ownerPath.slice(0, -1);
    const parentCandidateRaw = parentPath.length > 0
      ? JSON.stringify(parentPath.map(({ name, call_id }) => [name, call_id]))
      : null;
    const parentCandidate = parentCandidateRaw ? (remappedIds.get(parentCandidateRaw) ?? parentCandidateRaw) : null;
    const parentId = parentCandidate && seenIds.has(parentCandidate) ? parentCandidate : null;
    const nodeId = remappedIds.get(block.instanceKey) ?? block.instanceKey;

    const guardrailsCount = pendingMap.get(block.instanceKey) ?? 0;
    const hasRunning = msgStreaming && drafts.some((d) => d.status === 'processing' || d.status === 'running');
    const hasError = drafts.some((d) => d.isError || d.status === 'error');
    const hasCancelled = drafts.some((d) => d.status === 'cancelled');
    const status: ExecutionRunStatus = guardrailsCount > 0 || block.pausedForResume
      ? 'needs_you'
      : hasRunning ? 'running' : hasError ? 'failed' : hasCancelled ? 'stopped' : 'completed';

    const { kindLabel, isTemporary } = classifyRunKind(drafts);
    const model = drafts
      .map((d) => {
        const direct = d.toolMeta?.['ls_model_name'] ?? d.toolMeta?.['model_name'];
        if (typeof direct === 'string' && direct.trim()) return direct;
        const rm = d.toolMeta?.['response_metadata'] as Record<string, unknown> | undefined;
        return typeof rm?.['model_name'] === 'string' ? rm['model_name'] : undefined;
      })
      .find((m): m is string => typeof m === 'string' && m.trim() !== '');
    const dagCacheHit = drafts.some((d) => Boolean(d.toolMeta?.['dag_cache_hit'] || d.toolMeta?.['cache_hit']));
    const fanout = drafts.map((d) => d.toolMeta?.['fanout_v1'] as Record<string, unknown> | undefined).find(Boolean);
    const totalRaw = fanout?.['total'];
    const totalStr = typeof totalRaw === 'number' || typeof totalRaw === 'string' ? String(totalRaw) : '';
    const parallelGroup = fanout
      ? `${fanout['kind'] === 'map' ? 'Map' : 'Parallel'} · ${totalStr}`
      : undefined;

    const firstInputs = drafts.find((d) => d.toolInputs !== undefined && d.toolInputs !== '')?.toolInputs;
    const brief = firstInputs !== undefined ? convertJsonToString(firstInputs) : `${block.name} (Tier ${tier})`;

    const steps = buildRunSteps(drafts);

    return {
      id: nodeId,
      parentId,
      tier,
      name: block.name,
      kindLabel,
      isTemporary,
      dagCacheHit,
      status,
      parallelGroup,
      model,
      duration: formatActionsDuration(drafts, msgStreaming && hasRunning),
      startedAtMs: extractStartedAtMs(drafts),
      stepsCount: steps.length,
      brief,
      messageId: message.id,
      guardrailsCount,
      steerable: status === 'running',
      steps,
    };
  });

  // Attach child_call links onto parent nodes for direct "Open child transcript →" navigation
  const childrenByParent = new Map<string, ExecutionRunNode[]>();
  for (const node of builtNodes) {
    if (!node.parentId) continue;
    const list = childrenByParent.get(node.parentId) ?? [];
    list.push(node);
    childrenByParent.set(node.parentId, list);
  }
  for (const node of builtNodes) {
    const children = childrenByParent.get(node.id) ?? [];
    if (children.length === 0) {
      out.push(node);
      continue;
    }
    const childSteps: ExecutionRunStep[] = children.map((child) => ({
      id: `${node.id}-child-${child.id}`,
      kind: 'child_call',
      name: `${child.name} (T${child.tier})`,
      status: child.status === 'running' ? 'processing' : child.status === 'failed' ? 'error' : 'complete',
      isError: child.status === 'failed',
      summaryText: child.brief,
      childRunId: child.id,
    }));
    out.push({ ...node, steps: [...node.steps, ...childSteps] });
  }
}

/** Builds the unified flat+parent-linked run tree across all assistant turns in the transcript. */
export function buildTranscriptRuns(chatHistory: readonly ChatMessage[]): readonly ExecutionRunNode[] {
  const runs: ExecutionRunNode[] = [];
  const usedRunIds = new Set<string>();
  for (const message of chatHistory) {
    if (message.role === 'user') continue;
    collectToolActionRuns(message, runs, usedRunIds);
    collectCloudLanes(message.subAgents, message.id, null, runs, Boolean(message.isStreaming || message.isLoading));
  }
  return runs;
}

/** Propagates child `needs_you` / `running` statuses upward so parent nodes reflect active work. */
export function computeRunCounts(runs: readonly ExecutionRunNode[]): RunCounts {
  let running = 0;
  let needsYou = 0;
  let failed = 0;
  let completed = 0;
  for (const run of runs) {
    if (run.status === 'running') running += 1;
    else if (run.status === 'needs_you') needsYou += 1;
    else if (run.status === 'failed') failed += 1;
    else completed += 1;
  }
  return { running, needsYou, failed, completed, total: runs.length };
}

export function findPriorityRun(runs: readonly ExecutionRunNode[]): ExecutionRunNode | undefined {
  return runs.find((r) => r.status === 'needs_you') ?? runs.find((r) => r.status === 'running') ?? runs[0];
}
