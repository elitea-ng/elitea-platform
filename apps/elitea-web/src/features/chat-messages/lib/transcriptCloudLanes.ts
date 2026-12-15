import type { CloudSubAgentLane, SubAgentLaneStatus } from '@elitea/client-core/stream';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import { matchSubAgentLanesToActions } from './subAgentAnchors';
import type { SubAgentGroupable } from './subAgentGrouping';
import type { ExecutionRunNode, ExecutionRunStatus, ExecutionRunStep } from './transcriptRuns.types';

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

function extractTaskFieldFromObject(obj: Record<string, unknown>): string {
  for (const key of ['task', 'prompt', 'brief', 'instructions', 'message'] as const) {
    const val = obj[key];
    if (typeof val === 'string' && val.trim()) return val.trim();
    if (key === 'brief' && typeof val === 'object' && val !== null && !Array.isArray(val)) {
      const goal = (val as Record<string, unknown>)['goal'];
      if (typeof goal === 'string' && goal.trim()) return goal.trim();
    }
  }
  return '';
}

function extractSpawnTaskBrief(spawnAction: SubAgentGroupable | undefined): string {
  if (!spawnAction) return '';
  const inputs = asDraft(spawnAction).toolInputs;
  if (typeof inputs === 'string') {
    const trimmed = inputs.trim();
    if (!trimmed) return '';
    if (!trimmed.startsWith('{')) return trimmed;
    try {
      const parsed: unknown = JSON.parse(trimmed);
      if (typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)) {
        return extractTaskFieldFromObject(parsed as Record<string, unknown>);
      }
    } catch {
      return trimmed;
    }
    return '';
  }
  if (typeof inputs === 'object' && inputs !== null && !Array.isArray(inputs)) {
    return extractTaskFieldFromObject(inputs as Record<string, unknown>);
  }
  return '';
}

function isDuplicateFinalText(text: string, result: string | undefined): boolean {
  const trimmed = text.trim();
  if (!trimmed) return true;
  const resultTrimmed = result?.trim() ?? '';
  if (!resultTrimmed) return false;
  if (trimmed === resultTrimmed) return true;
  if (trimmed.length >= 20 && resultTrimmed.startsWith(trimmed)) return true;
  if (resultTrimmed.length >= 20 && trimmed.startsWith(resultTrimmed)) return true;
  return false;
}

/** Collects `CloudSubAgentLane` trees into `ExecutionRunNode` records for the transcript workbench. */
export function collectCloudLanes(
  lanes: readonly CloudSubAgentLane[] | undefined,
  toolActions: readonly SubAgentGroupable[] | undefined,
  messageId: string,
  parentId: string | null,
  out: ExecutionRunNode[],
  msgStreaming: boolean,
): void {
  if (!lanes?.length) return;
  const laneToSpawnAction = new Map<string, SubAgentGroupable>();
  if (parentId === null && toolActions?.length) {
    const { matchedByAction } = matchSubAgentLanesToActions(toolActions, lanes);
    for (const [action, matchedLane] of matchedByAction) {
      laneToSpawnAction.set(matchedLane.agentId, action);
    }
  }
  for (const lane of lanes) {
    const runId = `subagent:${lane.agentId}`;
    const steps: ExecutionRunStep[] = [];
    for (let idx = 0; idx < lane.items.length; idx++) {
      const item = lane.items[idx]!;
      if (item.type === 'text' && isDuplicateFinalText(item.text, lane.result)) continue;
      steps.push(laneStepFromItem(lane, item, idx));
    }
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
    const spawnAction =
      laneToSpawnAction.get(lane.agentId) ??
      toolActions?.find((action) => asDraft(action).id === lane.parentCallId);
    const delegatedBrief =
      extractSpawnTaskBrief(spawnAction) ||
      lane.brief ||
      lane.label ||
      lane.displayName ||
      'Subagent task.';
    const targetCallId = lane.agentId.trim() || undefined;
    out.push({
      id: runId,
      parentId,
      tier: lane.depth ?? 1,
      name: lane.displayName ?? lane.label ?? `Sub-agent ${lane.ordinal}`,
      kindLabel: 'Subagent',
      isTemporary: true,
      dagCacheHit: false,
      isPipeline: false,
      inPipelineSubtree: false,
      status: mapLaneStatus(lane.status),
      parallelGroup: lanes.length > 1 ? `Parallel · ${lanes.length}` : undefined,
      duration: '',
      stepsCount: lane.steps ?? steps.length,
      tokensLabel: tokens > 0 ? `${tokens.toLocaleString()} tokens` : undefined,
      brief: delegatedBrief,
      messageId,
      targetCallId,
      guardrailsCount: 0,
      steerable: msgStreaming && lane.status === 'running' && Boolean(targetCallId),
      steps,
    });
    if (childCount > 0) {
      collectCloudLanes(lane.children, toolActions, messageId, runId, out, msgStreaming);
    }
  }
}
