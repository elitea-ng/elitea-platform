import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { convertJsonToString } from '@/shared/lib/json';

import { actionBlockedNotice } from './answerBlockedNotices';
import type { ChatMessage } from './convertMessagesToChatHistory.types';
import { getActionOwnerPath, getSubAgentInstanceKey, getSubAgentName } from './executionHierarchy';
import { hasConcreteChildInnerSteps, isChildSelfWrapperAction } from './pipelineTimelineItems';
import { formatActionsDuration, isOrchestratorPlumbingAction, isReasoningAction } from './stepCategory';
import { isFanoutMemberEnvelopeAction, isFanoutSummaryContainerAction, isPipelineStateAction } from './stepNodeCategory';
import { partitionActionsIntoBlocks, type SubAgentGroupable } from './subAgentGrouping';
import { resolveChildRunBrief } from './transcriptBrief';
import { collectCloudLanes } from './transcriptCloudLanes';
import {
  buildRootPipelineNode,
  extractMapGroupKey,
  extractNodeChildPipelineState,
  extractPendingInterruptsMap,
  finalizePipelineRunSemantics,
  hasPipelinePauseCard,
} from './transcriptPipelineRuns';
import type { BuildTranscriptRunsOptions, ExecutionRunNode, ExecutionRunStatus, ExecutionRunStep, RunCounts } from './transcriptRuns.types';

export type { BuildTranscriptRunsOptions, ExecutionRunNode, ExecutionRunStatus, ExecutionRunStep, RunCounts } from './transcriptRuns.types';

function asDraft(action: SubAgentGroupable): ToolActionDraft {
  return action as unknown as ToolActionDraft;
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
    const isPipelineFlag = action.toolMeta?.['is_pipeline'] === true || action['is_pipeline'] === true;
    const toolkitType = action.toolMeta?.['toolkit_type'] ?? action['toolkit_type'] ?? action.toolMeta?.['agent_type'] ?? action['agent_type'];
    if (isPipelineFlag || toolkitType === 'pipeline') return { kindLabel: 'Saved Pipeline', isTemporary: false };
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

function buildRunSteps(actions: readonly ToolActionDraft[], ownerRunName?: string): ExecutionRunStep[] {
  const skipChildEnvelopes = ownerRunName ? hasConcreteChildInnerSteps(actions, ownerRunName) : false;
  const steps: ExecutionRunStep[] = [];
  for (let i = 0; i < actions.length; i++) {
    const draft = actions[i]!;
    if (
      skipChildEnvelopes &&
      (isFanoutMemberEnvelopeAction(draft) || isChildSelfWrapperAction(draft, ownerRunName))
    ) {
      continue;
    }
    const key = draft.id || `${draft.type}-${i}`;
    if (isReasoningAction(draft)) {
      const hasText = typeof draft.content === 'string' && draft.content.trim() !== '';
      const hasThink = typeof draft.thinking === 'string' && draft.thinking.trim() !== '';
      if (draft['hasThinking'] === false && !hasText && !hasThink && !draft.isError && draft.status !== 'error') {
        continue;
      }
      const content = typeof draft.thinking === 'string' && hasThink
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
    if (
      !isReasoningAction(draft) &&
      (isOrchestratorPlumbingAction(draft) || isPipelineStateAction(draft) || isFanoutSummaryContainerAction(draft))
    ) {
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

function isRootToolAction(draft: ToolActionDraft): boolean {
  return !draft.parent_agent_call_id && (!Array.isArray(draft.parent_agent_path) || draft.parent_agent_path.length === 0);
}

function isPipelineMessage(message: ChatMessage, isPipelineConversation: boolean): boolean {
  if (isPipelineConversation || message.isPipeline || message.pipelineStateMeta) return true;
  if (message.pipelineState && Object.keys(message.pipelineState).length > 0) return true;
  if (hasPipelinePauseCard(message)) return true;
  return (message.toolActions ?? []).some((raw) => {
    const draft = asDraft(raw);
    if (!isRootToolAction(draft)) return false;
    const meta = draft.toolMeta;
    return Boolean(
      meta?.['pipeline_node_v1'] ||
      meta?.['pipeline_state_v1'] ||
      meta?.['fanout_summary_v1'] ||
      meta?.['code_lifecycle_v1'] ||
      meta?.['node_type'] === 'pipeline_state' ||
      meta?.['is_pipeline'] === true,
    );
  });
}

function collectToolActionRuns(
  message: ChatMessage,
  out: ExecutionRunNode[],
  usedRunIds: Set<string>,
  isPipelineConversation: boolean,
  assistantName: string | undefined,
  triggerPrompt: string | undefined,
): string | null {
  const actions = message.toolActions ?? [];
  const msgIsPipeline = isPipelineMessage(message, isPipelineConversation);
  const interruptsMap = extractPendingInterruptsMap(message);
  const pendingMap = pendingInterruptKeysForMessage(message);
  const hasRootStaticPause = (pendingMap.get('__root__') ?? 0) > 0;
  const msgStreaming = Boolean(message.isStreaming || message.isLoading);

  if (actions.length === 0) {
    if (!msgIsPipeline && !message.subAgents?.length) return null;
    if (!msgIsPipeline) return null;
    const rootNode = buildRootPipelineNode({
      message,
      coordDrafts: [],
      steps: [],
      rootInterrupts: interruptsMap.get('__root__') ?? [],
      hasRootStaticPause,
      childRuns: [],
      msgStreaming,
      assistantName,
      triggerPrompt,
    });
    usedRunIds.add(rootNode.id);
    out.push(rootNode);
    return rootNode.id;
  }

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

  const subBlocks = blocks.filter((b): b is Extract<typeof b, { kind: 'sub' }> => b.kind === 'sub');
  const coordDrafts = blocks
    .filter((b): b is Extract<typeof b, { kind: 'coord' }> => b.kind === 'coord')
    .flatMap((b) => b.actions.map(asDraft));

  const rootId = msgIsPipeline ? `pipeline:${message.id}` : null;
  if (rootId) usedRunIds.add(rootId);

  const remappedIds = new Map<string, string>();
  for (const b of subBlocks) {
    const unique = usedRunIds.has(b.instanceKey) ? `${message.id}::${b.instanceKey}` : b.instanceKey;
    usedRunIds.add(unique);
    remappedIds.set(b.instanceKey, unique);
  }
  const seenIds = new Set(subBlocks.map((b) => remappedIds.get(b.instanceKey) ?? b.instanceKey));

  const builtNodes: ExecutionRunNode[] = subBlocks.map((block) => {
    const drafts = block.actions.map(asDraft);
    const ownerPath = getActionOwnerPath(drafts[0]);
    const tier = Math.max(1, ownerPath.length);
    const parentPath = ownerPath.slice(0, -1);
    const parentCandidateRaw = parentPath.length > 0
      ? JSON.stringify(parentPath.map(({ name, call_id }) => [name, call_id]))
      : null;
    const parentCandidate = parentCandidateRaw ? (remappedIds.get(parentCandidateRaw) ?? parentCandidateRaw) : null;
    const parentId = parentCandidate && seenIds.has(parentCandidate) ? parentCandidate : rootId;
    const nodeId = remappedIds.get(block.instanceKey) ?? block.instanceKey;

    const guardrailsCount = pendingMap.get(block.instanceKey) ?? 0;
    const hasRunning = msgStreaming && drafts.some((d) => d.status === 'processing' || d.status === 'running');
    const hasError = drafts.some((d) => d.isError || d.status === 'error');
    const hasCancelled = drafts.some((d) => d.status === 'cancelled');
    const status: ExecutionRunStatus = guardrailsCount > 0 || block.pausedForResume
      ? 'needs_you'
      : hasRunning ? 'running' : hasError ? 'failed' : hasCancelled ? 'stopped' : 'completed';

    const { kindLabel, isTemporary } = classifyRunKind(drafts);
    const isPipelineNode = kindLabel === 'Saved Pipeline' || ownerPath.some((tier) => Boolean((tier as { readonly is_pipeline?: unknown }).is_pipeline));
    const ownerCallId = ownerPath.at(-1)?.call_id ?? drafts.map((d) => d.parent_agent_call_id).find((v): v is string => typeof v === 'string' && v.trim() !== '');
    const targetCallId = !isPipelineNode && !msgIsPipeline ? ownerCallId : undefined;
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

    const { brief, briefTraceStep } = resolveChildRunBrief(drafts, block.name);
    const steps = buildRunSteps(drafts, block.name);
    const childState = extractNodeChildPipelineState(message, drafts);

    return {
      id: nodeId,
      parentId,
      tier,
      name: block.name,
      kindLabel,
      isTemporary,
      dagCacheHit,
      isPipeline: isPipelineNode,
      inPipelineSubtree: isPipelineNode || msgIsPipeline,
      mapGroupKey: extractMapGroupKey(drafts, block.name),
      status,
      parallelGroup,
      model,
      duration: formatActionsDuration(drafts, msgStreaming && hasRunning),
      startedAtMs: extractStartedAtMs(drafts),
      stepsCount: steps.length,
      brief,
      briefTraceStep,
      messageId: message.id,
      targetCallId,
      guardrailsCount,
      steerable: !isPipelineNode && !msgIsPipeline && status === 'running' && (tier === 0 || Boolean(targetCallId)),
      steps,
      rawActions: drafts,
      pipelineState: childState?.state,
      ...(childState?.meta ? { pipelineStateMeta: childState.meta } : {}),
      pipelineStateWriters: childState?.writers,
      pendingInterrupts: interruptsMap.get(block.instanceKey),
    };
  });

  if (rootId) {
    out.push(
      buildRootPipelineNode({
        message,
        coordDrafts,
        steps: buildRunSteps(coordDrafts),
        rootInterrupts: interruptsMap.get('__root__') ?? [],
        hasRootStaticPause,
        childRuns: builtNodes,
        msgStreaming,
        assistantName,
        triggerPrompt,
      }),
    );
  }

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
  return rootId;
}

/** Builds the unified flat+parent-linked run tree across all assistant turns in the transcript. */
export function buildTranscriptRuns(
  chatHistory: readonly ChatMessage[],
  options?: BuildTranscriptRunsOptions,
): readonly ExecutionRunNode[] {
  const runs: ExecutionRunNode[] = [];
  const usedRunIds = new Set<string>();
  const streamingMessageIds = new Set<string>();
  const isPipelineConversation = Boolean(options?.isPipelineConversation);
  const assistantName = options?.assistantName;

  let lastUserPrompt: string | undefined;
  for (const message of chatHistory) {
    if (message.role === 'user') {
      const trimmed = typeof message.content === 'string' ? message.content.trim() : '';
      if (trimmed) lastUserPrompt = trimmed;
      continue;
    }
    if (message.isStreaming || message.isLoading) streamingMessageIds.add(message.id);
    const rootId = collectToolActionRuns(message, runs, usedRunIds, isPipelineConversation, assistantName, lastUserPrompt);
    collectCloudLanes(
      message.subAgents,
      message.toolActions,
      message.id,
      rootId,
      runs,
      Boolean(message.isStreaming || message.isLoading),
    );
  }

  return finalizePipelineRunSemantics(runs, streamingMessageIds, Boolean(options?.isStopping));
}

/** Propagates child `needs_you` / `running` statuses upward so parent nodes reflect active work. */
export function computeRunCounts(runs: readonly ExecutionRunNode[]): RunCounts {
  let running = 0;
  let needsYou = 0;
  let failed = 0;
  let completed = 0;
  for (const run of runs) {
    if (run.status === 'running' || run.status === 'stopping') running += 1;
    else if (run.status === 'needs_you') needsYou += 1;
    else if (run.status === 'failed') failed += 1;
    else completed += 1;
  }
  return { running, needsYou, failed, completed, total: runs.length };
}

export function findPriorityRun(runs: readonly ExecutionRunNode[]): ExecutionRunNode | undefined {
  return (
    runs.find((r) => r.status === 'needs_you') ??
    runs.find((r) => r.status === 'running' || r.status === 'stopping') ??
    runs[0]
  );
}
