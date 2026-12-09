import type { CloudSubAgentLane, SubAgentLaneStatus } from '@elitea/client-core/stream';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import type { SubAgentGroupable } from './subAgentGrouping';

function asDraft(action: SubAgentGroupable): ToolActionDraft {
  return action as unknown as ToolActionDraft;
}

function asText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  if (typeof value === 'object' && value !== null && !Array.isArray(value)) {
    return value as Record<string, unknown>;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (trimmed.startsWith('{') && trimmed.endsWith('}')) {
      try {
        const parsed: unknown = JSON.parse(trimmed);
        if (typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)) {
          return parsed as Record<string, unknown>;
        }
      } catch {
        return undefined;
      }
    }
  }
  return undefined;
}

function firstText(record: Record<string, unknown> | undefined, keys: readonly string[]): string {
  if (!record) return '';
  for (const key of keys) {
    const text = asText(record[key]);
    if (text) return text;
  }
  return '';
}

function isCoordinatorTool(draft: ToolActionDraft, toolName: string): boolean {
  if (draft.type !== 'tool') return false;
  if (draft.parent_agent_name || draft.toolMeta?.['parent_agent_name']) return false;
  const name = asText(draft.name).toLowerCase();
  const originalName = asText(draft.original_name).toLowerCase();
  return name === toolName || originalName === toolName;
}

function spawnTargetLabel(draft: ToolActionDraft): string {
  const metaTarget = asText(draft.toolMeta?.['display_target']);
  if (metaTarget) return metaTarget;
  const inputs = asRecord(draft.toolInputs);
  const profile = asRecord(inputs?.['profile']);
  return (
    firstText(profile, ['name', 'display_name']) ||
    firstText(inputs, ['display_name', 'label', 'name'])
  );
}

export interface SubAgentAnchorMatch {
  readonly matchedByAction: ReadonlyMap<SubAgentGroupable, CloudSubAgentLane>;
  readonly unmatchedLanes: readonly CloudSubAgentLane[];
}

/**
 * Matches top-level `answer.subAgents` lanes onto coordinator `spawn_agent`
 * actions so they render chronologically inside `Worked for ...`.
 * Unmatched lanes stay in `unmatchedLanes` for fallback rendering.
 */
export function matchSubAgentLanesToActions(
  actions: readonly SubAgentGroupable[],
  subAgents: readonly CloudSubAgentLane[] | undefined,
): SubAgentAnchorMatch {
  const lanes = subAgents ?? [];
  if (lanes.length === 0 || actions.length === 0) {
    return { matchedByAction: new Map(), unmatchedLanes: lanes };
  }

  const spawnActions = actions.filter((action) => isCoordinatorTool(asDraft(action), 'spawn_agent'));
  if (spawnActions.length === 0) {
    return { matchedByAction: new Map(), unmatchedLanes: lanes };
  }

  const matchedByAction = new Map<SubAgentGroupable, CloudSubAgentLane>();
  const usedLaneIds = new Set<string>();

  // Pass 1: exact live parentCallId === action.id match.
  for (const action of spawnActions) {
    const id = asText(asDraft(action).id);
    if (!id) continue;
    const lane = lanes.find((candidate) => !usedLaneIds.has(candidate.agentId) && candidate.parentCallId === id);
    if (lane) {
      matchedByAction.set(action, lane);
      usedLaneIds.add(lane.agentId);
    }
  }

  // Pass 2: match restored/display_target spawn_agent actions by display name or label.
  for (const action of spawnActions) {
    if (matchedByAction.has(action)) continue;
    const target = spawnTargetLabel(asDraft(action)).toLowerCase();
    if (!target) continue;
    const lane = lanes.find(
      (candidate) =>
        !usedLaneIds.has(candidate.agentId) &&
        (asText(candidate.displayName).toLowerCase() === target || asText(candidate.label).toLowerCase() === target),
    );
    if (lane) {
      matchedByAction.set(action, lane);
      usedLaneIds.add(lane.agentId);
    }
  }

  // Pass 3: pair remaining unmatched spawn_agent anchors in start order.
  const remainingLanes = lanes.filter((candidate) => !usedLaneIds.has(candidate.agentId));
  let remainingCursor = 0;
  for (const action of spawnActions) {
    if (matchedByAction.has(action)) continue;
    const lane = remainingLanes[remainingCursor];
    if (!lane) break;
    matchedByAction.set(action, lane);
    usedLaneIds.add(lane.agentId);
    remainingCursor += 1;
  }

  return {
    matchedByAction,
    unmatchedLanes: lanes.filter((candidate) => !usedLaneIds.has(candidate.agentId)),
  };
}

/** Returns true for coordinator `close_agent` tool calls. */
export function isCloseAgentAction(action: SubAgentGroupable): boolean {
  return isCoordinatorTool(asDraft(action), 'close_agent');
}

function findLaneByAgentId(lanes: readonly CloudSubAgentLane[] | undefined, agentId: string): CloudSubAgentLane | undefined {
  if (!lanes || !agentId) return undefined;
  for (const lane of lanes) {
    if (lane.agentId === agentId) return lane;
    const child = findLaneByAgentId(lane.children, agentId);
    if (child) return child;
  }
  return undefined;
}

export interface CloseAgentInfo {
  readonly agentId: string;
  readonly agentName: string;
  readonly status: SubAgentLaneStatus;
  readonly resultText: string;
  readonly runId: string | undefined;
}

/** Extracts delegated agent identity and clean summary result from a `close_agent` action. */
export function resolveCloseAgentInfo(
  action: {
    readonly toolInputs?: unknown;
    readonly toolOutputs?: unknown;
    readonly content?: string | undefined;
    readonly toolMeta?: Record<string, unknown> | undefined;
    readonly status?: string | undefined;
    readonly isError?: boolean | undefined;
  },
  subAgents: readonly CloudSubAgentLane[] | undefined,
  detail?: { readonly toolInputs?: unknown; readonly output?: string },
): CloseAgentInfo {
  const inputs = asRecord(action.toolInputs) ?? asRecord(detail?.toolInputs);
  const rawOutput = action.toolOutputs ?? action.content ?? detail?.output;
  const outputs = asRecord(rawOutput) ?? asRecord(detail?.output);

  const agentId =
    firstText(inputs, ['agent_id', 'agentId', 'id']) ||
    firstText(outputs, ['agent_id', 'agentId', 'id']);
  const lane = findLaneByAgentId(subAgents, agentId);

  const metaTarget = asText(action.toolMeta?.['display_target']);
  const explicitName =
    lane?.displayName ??
    lane?.label ??
    (firstText(outputs, ['display_name', 'agent_name', 'name']) ||
      firstText(inputs, ['display_name', 'agent_name', 'name']) ||
      metaTarget ||
      (lane ? `Sub-agent ${lane.ordinal}` : 'Subagent'));

  const structuredResult =
    firstText(outputs, ['result', 'summary', 'output', 'message', 'text', 'response', 'error']) ||
    firstText(asRecord(outputs?.['Completed']), ['result', 'summary', 'output']) ||
    firstText(asRecord(outputs?.['Failed']), ['error', 'message']);
  const rawTextFallback =
    typeof rawOutput === 'string' && !rawOutput.trim().startsWith('{')
      ? rawOutput.trim()
      : typeof detail?.output === 'string' && !detail.output.trim().startsWith('{')
        ? detail.output.trim()
        : '';
  const resultText = structuredResult || rawTextFallback || lane?.result || '';

  const rawStatus = firstText(outputs, ['status']).toLowerCase();
  const status: SubAgentLaneStatus =
    lane?.status ??
    (action.isError || action.status === 'error' || rawStatus === 'failed' || rawStatus === 'error'
      ? 'failed'
      : rawStatus === 'cancelled'
        ? 'cancelled'
        : rawStatus === 'budget_exhausted'
          ? 'budget_exhausted'
          : 'completed');

  const resolvedId = lane?.agentId ?? agentId;
  return {
    agentId: resolvedId,
    agentName: explicitName,
    status,
    resultText,
    runId: resolvedId ? `subagent:${resolvedId}` : undefined,
  };
}
