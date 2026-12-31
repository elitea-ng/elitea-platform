import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import type { ChatMessage } from './convertMessagesToChatHistory.types';
import { getSubAgentInstanceKey } from './executionHierarchy';
import { ownProp, type ChildPipelineStateEntry } from './pipelineStateView';
import { formatActionsDuration } from './stepCategory';
import type { ExecutionRunNode, ExecutionRunStatus, ExecutionRunStep } from './transcriptRuns.types';

function readRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

export function extractPendingInterruptsMap(message: ChatMessage): Map<string, Record<string, unknown>[]> {
  const result = new Map<string, Record<string, unknown>[]>();
  const rawList = Array.isArray(message.hitlInterrupts) && message.hitlInterrupts.length > 0
    ? message.hitlInterrupts
    : message.hitlInterrupt
      ? [message.hitlInterrupt]
      : [];
  for (const raw of rawList) {
    if (!raw || typeof raw !== 'object') continue;
    const item = raw as Record<string, unknown>;
    if (item['decided'] || item['hidden']) continue;
    const key = getSubAgentInstanceKey(item) || '__root__';
    result.set(key, [...(result.get(key) ?? []), item]);
  }
  return result;
}

/** The guardrail types of a pause a pipeline's own node makes (`hitl` node, authored static pause). */
const PIPELINE_PAUSE_TYPES: ReadonlySet<string> = new Set(['pipeline_hitl', 'pipeline_static']);

function interruptsOf(message: ChatMessage): readonly unknown[] {
  if (Array.isArray(message.hitlInterrupts) && message.hitlInterrupts.length > 0) return message.hitlInterrupts;
  return message.hitlInterrupt ? [message.hitlInterrupt] : [];
}

function hasNonEmptyString(value: unknown): boolean {
  return typeof value === 'string' && value.trim().length > 0;
}

function isRootInterrupt(item: Record<string, unknown>): boolean {
  if (hasNonEmptyString(item['parent_agent_name']) || hasNonEmptyString(item['parent_agent_call_id'])) {
    return false;
  }
  const path = item['parent_agent_path'];
  return !Array.isArray(path) || path.length === 0;
}

/**
 * Whether the message paused at a root pipeline's own pause node (#3544). Such
 * a pause is the only pipeline signal a turn that starts at a `hitl` node has:
 * no node ran before it, so without this the turn was not read as a pipeline
 * run, and the chat had no run details and no Stop during the pause.
 *
 * Child interrupts raised inside an agent or orchestrator run carry parent
 * ancestry and must not promote the whole message to a root pipeline run.
 */
export function hasPipelinePauseCard(message: ChatMessage): boolean {
  return interruptsOf(message).some((raw) => {
    const item = readRecord(raw);
    if (!item || !isRootInterrupt(item)) return false;
    const type = item['guardrail_type'];
    return typeof type === 'string' && PIPELINE_PAUSE_TYPES.has(type);
  });
}

/** One In progress step per node the run waits at, so the run details show where it stopped (#3544). */
function waitingSteps(rootId: string, interrupts: readonly Record<string, unknown>[]): ExecutionRunStep[] {
  const steps: ExecutionRunStep[] = [];
  interrupts.forEach((item, index) => {
    // A pipeline's own pause node only: a sensitive tool's card is the tool's step, not a node of the graph.
    const type = item['guardrail_type'];
    if (typeof type !== 'string' || !PIPELINE_PAUSE_TYPES.has(type)) return;
    const node = item['node_name'];
    if (typeof node !== 'string' || node === '') return;
    const message = item['message'];
    steps.push({
      id: `${rootId}-waiting-${index}`,
      kind: 'waiting',
      name: node,
      status: 'processing',
      summaryText: typeof message === 'string' ? message : '',
    });
  });
  return steps;
}

export function extractMapGroupKey(drafts: readonly ToolActionDraft[], fallbackName: string): string | undefined {
  for (const draft of drafts) {
    const fanout = readRecord(draft.toolMeta?.['fanout_v1']);
    if (fanout?.['kind'] !== 'map') continue;
    const activation = typeof fanout['activation'] === 'string' && fanout['activation'].trim() ? fanout['activation'].trim() : '';
    const node = typeof fanout['node'] === 'string' && fanout['node'].trim() ? fanout['node'].trim() : fallbackName;
    return activation ? `${node}:${activation}` : node;
  }
  return undefined;
}

export function extractNodeChildPipelineState(
  message: ChatMessage,
  drafts: readonly ToolActionDraft[],
): ChildPipelineStateEntry | undefined {
  const map = message.childPipelineStates as Readonly<Record<string, ChildPipelineStateEntry>> | undefined;
  if (!map) return undefined;
  for (const draft of drafts) {
    const instanceKey = getSubAgentInstanceKey(draft);
    const hitByPath = instanceKey ? (ownProp(map, instanceKey) as ChildPipelineStateEntry | undefined) : undefined;
    if (hitByPath) return hitByPath;
    const callId = draft.parent_agent_call_id || draft.id;
    const hitByCallId = callId ? (ownProp(map, callId) as ChildPipelineStateEntry | undefined) : undefined;
    if (hitByCallId) return hitByCallId;
  }
  return undefined;
}

export interface RootPipelineParams {
  readonly message: ChatMessage;
  readonly coordDrafts: readonly ToolActionDraft[];
  readonly steps: readonly ExecutionRunStep[];
  readonly rootInterrupts: readonly Record<string, unknown>[];
  readonly hasRootStaticPause: boolean;
  readonly childRuns: readonly ExecutionRunNode[];
  readonly msgStreaming: boolean;
  readonly assistantName?: string | undefined;
  readonly triggerPrompt?: string | undefined;
}

export function buildRootPipelineNode({
  message,
  coordDrafts,
  steps,
  rootInterrupts,
  hasRootStaticPause,
  childRuns,
  msgStreaming,
  assistantName,
  triggerPrompt,
}: RootPipelineParams): ExecutionRunNode {
  const guardrailsCount = rootInterrupts.length + (hasRootStaticPause ? 1 : 0);
  const childRunning = childRuns.some((c) => c.status === 'running' || c.status === 'stopping');
  const childFailed = childRuns.some((c) => c.status === 'failed');
  const hasRunning = msgStreaming && (childRunning || coordDrafts.some((d) => d.status === 'processing' || d.status === 'running'));
  const hasError = childFailed || Boolean(message.exception) || coordDrafts.some((d) => d.isError || d.status === 'error');
  const hasCancelled = coordDrafts.some((d) => d.status === 'cancelled');
  const status: ExecutionRunStatus = guardrailsCount > 0
    ? 'needs_you'
    : hasRunning
      ? 'running'
      : hasError
        ? 'failed'
        : hasCancelled
          ? 'stopped'
          : 'completed';

  const rootId = `pipeline:${message.id}`;
  const childLinks: ExecutionRunStep[] = childRuns
    .filter((c) => c.parentId === null || c.parentId === rootId)
    .map((child) => ({
      id: `${rootId}-child-${child.id}`,
      kind: 'child_call',
      name: `${child.name} (T${child.tier})`,
      status: child.status === 'running' ? 'processing' : child.status === 'failed' ? 'error' : 'complete',
      isError: child.status === 'failed',
      summaryText: child.brief,
      childRunId: child.id,
    }));

  const combinedSteps = [...steps, ...childLinks, ...waitingSteps(rootId, rootInterrupts)];
  const rootName = message.authorName?.trim() || assistantName?.trim() || 'Pipeline';
  return {
    id: rootId,
    parentId: null,
    tier: 0,
    name: rootName,
    kindLabel: 'Pipeline',
    isTemporary: false,
    dagCacheHit: false,
    isPipeline: true,
    inPipelineSubtree: true,
    status,
    duration: formatActionsDuration(coordDrafts, msgStreaming && hasRunning),
    stepsCount: combinedSteps.length,
    brief: triggerPrompt?.trim() ?? '',
    messageId: message.id,
    guardrailsCount,
    steerable: false,
    steps: combinedSteps,
    rawActions: coordDrafts,
    pipelineState: message.pipelineState,
    pipelineStateMeta: message.pipelineStateMeta,
    pipelineStateWriters: message.pipelineStateWriters,
    pendingInterrupts: rootInterrupts,
  };
}

/**
 * Propagates `inPipelineSubtree`, stopping status, and zero-steering
 * invariants top-down across an ordered run list for all parents/descendants.
 */
export function finalizePipelineRunSemantics(
  runs: readonly ExecutionRunNode[],
  streamingMessageIds: ReadonlySet<string>,
  isStopping: boolean,
): readonly ExecutionRunNode[] {
  const byId = new Map(runs.map((run) => [run.id, run]));
  const memo = new Map<string, boolean>();

  const resolvesInPipeline = (run: ExecutionRunNode, visiting = new Set<string>()): boolean => {
    const cached = memo.get(run.id);
    if (cached !== undefined) return cached;
    if (run.isPipeline || run.inPipelineSubtree) {
      memo.set(run.id, true);
      return true;
    }
    if (!run.parentId || visiting.has(run.id)) {
      memo.set(run.id, false);
      return false;
    }
    visiting.add(run.id);
    const parent = byId.get(run.parentId);
    const result = parent ? resolvesInPipeline(parent, visiting) : false;
    memo.set(run.id, result);
    return result;
  };

  return runs.map((run) => {
    const inPipelineSubtree = resolvesInPipeline(run);
    const status: ExecutionRunStatus =
      isStopping && run.status === 'running' && streamingMessageIds.has(run.messageId)
        ? 'stopping'
        : run.status;
    const baseSteerable = run.steerable && streamingMessageIds.has(run.messageId);
    const targetCallId = run.isPipeline || inPipelineSubtree ? undefined : run.targetCallId;
    return {
      ...run,
      inPipelineSubtree,
      targetCallId,
      status,
      steerable: baseSteerable && !run.isPipeline && !inPipelineSubtree && status === 'running' && (run.tier === 0 || Boolean(targetCallId)),
    };
  });
}
