import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import { getActionOwnerPath } from './executionHierarchy';
import { formatActionsDuration } from './stepCategory';
import { isCodeDebugOnlyAction, isCodePipelineAction } from './stepNodeCategory';

type CodePhaseName = 'preparation' | 'hydration' | 'execution';
type CodePhaseStatus = 'started' | 'completed' | 'failed';

export interface CodePhaseSummary {
  readonly phase: CodePhaseName;
  readonly status: CodePhaseStatus;
  readonly durationLabel?: string | undefined;
  readonly error?: string | undefined;
  readonly stdout?: string | undefined;
  readonly stderr?: string | undefined;
  readonly detail?: unknown;
  readonly action: ToolActionDraft;
}

export interface GroupedCodeNode {
  readonly id: string;
  readonly nodeId: string;
  readonly language: string;
  readonly status: 'running' | 'complete' | 'failed';
  readonly durationLabel: string;
  readonly totalDurationMs?: number | undefined;
  readonly stateDelta?: string | undefined;
  readonly resultPreview?: unknown;
  readonly outputKeys?: readonly string[] | undefined;
  readonly outputTruncated?: boolean | undefined;
  readonly errorPhase?: CodePhaseName | undefined;
  readonly errorMessage?: string | undefined;
  readonly phases: readonly CodePhaseSummary[];
  readonly debugProof?: unknown;
  readonly debugAction?: ToolActionDraft | undefined;
  readonly resultAction?: ToolActionDraft | undefined;
  readonly rawActions: readonly ToolActionDraft[];
  readonly createdAt?: string | undefined;
  readonly endedAt?: string | undefined;
}

const PHASE_NAMES = new Set<CodePhaseName>(['preparation', 'hydration', 'execution']);

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function str(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function ownerScopeKey(action: ToolActionDraft): string {
  const path = getActionOwnerPath(action);
  if (path.length > 0) return JSON.stringify(path.map(({ name, call_id }) => [name, call_id]));
  return action.parent_agent_call_id || action.parent_agent_name || '__root__';
}

function parsePhaseFromName(name: string | undefined): { readonly nodeId?: string; readonly phase?: CodePhaseName } {
  if (!name) return {};
  const parts = name.split(' / ');
  if (parts.length !== 2) return {};
  const nodeId = parts[0]?.trim();
  const phase = parts[1]?.trim().toLowerCase() as CodePhaseName;
  return nodeId && PHASE_NAMES.has(phase) ? { nodeId, phase } : {};
}

function isDebugAction(action: ToolActionDraft): boolean {
  const meta = action.toolMeta;
  if (typeof action.id === 'string' && action.id.startsWith('code-debug-')) return true;
  if (typeof action.name === 'string' && action.name.endsWith(' / debug export')) return true;
  return (
    meta?.['code_debug_v1'] !== undefined &&
    meta['code_lifecycle_v1'] === undefined &&
    meta['code_result_v1'] === undefined
  );
}

interface ParsedCodeActionMeta {
  readonly scope: string;
  readonly nodeId: string;
  readonly activationId?: string | undefined;
  readonly language?: string | undefined;
  readonly phase?: CodePhaseName | undefined;
  readonly phaseStatus?: CodePhaseStatus | undefined;
  readonly isDebug: boolean;
  readonly hasResult: boolean;
}

function parseCodeActionMeta(action: ToolActionDraft): ParsedCodeActionMeta {
  const meta = action.toolMeta ?? {};
  const lifecycle = asRecord(meta['code_lifecycle_v1']);
  const result = asRecord(meta['code_result_v1']);
  const debug = asRecord(meta['code_debug_v1']);
  const nameParsed = parsePhaseFromName(action.name);

  const nodeId =
    str(lifecycle?.['node_id']) ||
    str(result?.['node_id']) ||
    str(debug?.['node_id']) ||
    str(meta['langgraph_node']) ||
    str(meta['original_name']) ||
    nameParsed.nodeId ||
    str(action.name).replace(/\s*\/\s*debug export$/i, '') ||
    'code';

  const activationId =
    str(lifecycle?.['activation_id']) ||
    str(result?.['activation_id']) ||
    str(debug?.['activation_id']) ||
    undefined;

  const language =
    str(lifecycle?.['language']) ||
    str(result?.['language']) ||
    str(meta['language']) ||
    undefined;

  const rawPhase = (str(lifecycle?.['phase']).toLowerCase() || nameParsed.phase || '') as CodePhaseName;
  const phase = PHASE_NAMES.has(rawPhase) ? rawPhase : undefined;

  let phaseStatus: CodePhaseStatus | undefined;
  if (phase) {
    const ls = str(lifecycle?.['status']).toLowerCase();
    if (ls === 'failed' || action.isError || action.status === 'error') phaseStatus = 'failed';
    else if (ls === 'completed' || action.status === 'complete') phaseStatus = 'completed';
    else phaseStatus = 'started';
  }

  return {
    scope: ownerScopeKey(action),
    nodeId,
    activationId,
    language,
    phase,
    phaseStatus,
    isDebug: isDebugAction(action),
    hasResult: result !== undefined || (!phase && !isDebugAction(action)),
  };
}

function formatMs(ms: number): string {
  if (ms < 1000) return `${Math.round(ms)}ms`;
  return `${(ms / 1000).toFixed(ms >= 10_000 ? 1 : 2)}s`;
}

function phaseDurationLabel(action: ToolActionDraft): string | undefined {
  const lc = asRecord(action.toolMeta?.['code_lifecycle_v1']);
  const rawMs = lc?.['duration_ms'] ?? action.toolMeta?.['duration_ms'];
  if (typeof rawMs === 'number' && Number.isFinite(rawMs) && rawMs >= 0) {
    return formatMs(rawMs);
  }
  const start = typeof action.created_at === 'string' ? Date.parse(action.created_at) : NaN;
  const endRaw = action.ended_at || action.timestamp;
  const end = typeof endRaw === 'string' ? Date.parse(endRaw) : NaN;
  if (!Number.isFinite(start) || !Number.isFinite(end)) return undefined;
  const delta = Math.max(0, end - start);
  if (delta === 0) return '<1s';
  return formatMs(delta);
}

function extractResultPayload(resultAction: ToolActionDraft | undefined): unknown {
  if (!resultAction) return undefined;
  if (resultAction.toolOutputs !== undefined && resultAction.toolOutputs !== null && resultAction.toolOutputs !== '') {
    return resultAction.toolOutputs;
  }
  const cr = asRecord(resultAction.toolMeta?.['code_result_v1']);
  if (cr) {
    if (cr['structured_output'] !== undefined && cr['structured_output'] !== null) return cr['structured_output'];
    if (cr['result'] !== undefined && cr['result'] !== null) return cr['result'];
    if (cr['output'] !== undefined && cr['output'] !== null) return cr['output'];
  }
  return undefined;
}

function formatCodeErrorMessage(phase: CodePhaseName | undefined, rawMessage: string): string {
  const trimmed = rawMessage.trim();
  if (!trimmed) return phase ? `[${phase}] Code execution failed` : 'Code execution failed';
  if (phase && !trimmed.startsWith(`[${phase}]`)) return `[${phase}] ${trimmed}`;
  return trimmed;
}

function buildGroupedCodeNode(id: string, actions: readonly ToolActionDraft[], metaList: readonly ParsedCodeActionMeta[]): GroupedCodeNode {
  const first = actions[0]!;
  const firstMeta = metaList[0]!;
  const language = metaList.map((m) => m.language).find(Boolean) || 'python';
  const phases: CodePhaseSummary[] = [];
  let debugAction: ToolActionDraft | undefined;
  let resultAction: ToolActionDraft | undefined;

  let summedMs = 0;
  let hasDurationMs = false;

  for (let i = 0; i < actions.length; i++) {
    const action = actions[i]!;
    const meta = metaList[i]!;
    if (meta.isDebug || action.toolMeta?.['code_debug_v1'] !== undefined) {
      debugAction = action;
    }
    if (meta.phase && meta.phaseStatus) {
      const lc = asRecord(action.toolMeta?.['code_lifecycle_v1']);
      const rawMs = lc?.['duration_ms'];
      if (typeof rawMs === 'number' && Number.isFinite(rawMs) && rawMs >= 0) {
        summedMs += rawMs;
        hasDurationMs = true;
      }
      const errorText = meta.phaseStatus === 'failed'
        ? (str(lc?.['error']) || str(lc?.['message']) || str(action.content) || str(asRecord(action.toolOutputs)?.['error']) || 'Phase failed')
        : undefined;
      phases.push({
        phase: meta.phase,
        status: meta.phaseStatus,
        durationLabel: phaseDurationLabel(action),
        error: errorText,
        stdout: str(lc?.['stdout']) || undefined,
        stderr: str(lc?.['stderr']) || undefined,
        detail: lc,
        action,
      });
    }
    if (meta.hasResult) {
      resultAction = action;
    }
  }

  const resultMeta = asRecord(resultAction?.toolMeta?.['code_result_v1']);
  const phaseTimings = asRecord(resultMeta?.['phase_timings_ms']);
  if (phaseTimings) {
    let timingMs = 0;
    let foundTiming = false;
    for (const p of phases) {
      const val = phaseTimings[p.phase];
      if (typeof val === 'number' && Number.isFinite(val) && val >= 0) {
        timingMs += val;
        foundTiming = true;
      }
    }
    if (!hasDurationMs && foundTiming) {
      summedMs = timingMs;
      hasDurationMs = true;
    }
  }
  const enrichedPhases: CodePhaseSummary[] = phases.map((p) => {
    const val = phaseTimings?.[p.phase];
    if (!p.durationLabel && typeof val === 'number' && Number.isFinite(val) && val >= 0) {
      return { ...p, durationLabel: formatMs(val) };
    }
    return p;
  });

  const failedPhase = enrichedPhases.find((p) => p.status === 'failed');
  const anyErrorAction = actions.find(
    (a) => a.isError || a.status === 'error' || a.toolMeta?.['finish_reason'] === 'error',
  );
  const resultFailed = str(resultMeta?.['status']).toLowerCase() === 'failed';
  const isFailed = Boolean(failedPhase || anyErrorAction || resultFailed);
  const isRunning = !isFailed && (
    enrichedPhases.some((p) => p.status === 'started') ||
    actions.some((a) => a.status === 'processing' || a.status === 'running')
  );
  const status: GroupedCodeNode['status'] = isFailed ? 'failed' : isRunning ? 'running' : 'complete';

  const stateDelta =
    str(resultMeta?.['state_delta']) ||
    actions.map((a) => str(a.toolMeta?.['state_delta'])).find(Boolean) ||
    undefined;

  const phaseError = asRecord(resultMeta?.['phase_error']);
  const rawErrPhase = (str(phaseError?.['phase']).toLowerCase() || str(resultMeta?.['error_phase']).toLowerCase() || failedPhase?.phase || '') as CodePhaseName;
  const errorPhase = PHASE_NAMES.has(rawErrPhase) ? rawErrPhase : undefined;
  const rawErrMsg =
    str(phaseError?.['message']) ||
    str(resultMeta?.['error']) ||
    failedPhase?.error ||
    (anyErrorAction ? str(anyErrorAction.content) || str(asRecord(anyErrorAction.toolOutputs)?.['error']) : '');
  const outputKeys = Array.isArray(resultMeta?.['output_keys'])
    ? resultMeta['output_keys'].filter((k): k is string => typeof k === 'string')
    : undefined;
  const outputTruncated = resultMeta?.['output_truncated'] === true ? true : undefined;

  return {
    id,
    nodeId: firstMeta.nodeId,
    language,
    status,
    durationLabel: hasDurationMs ? formatMs(summedMs) : formatActionsDuration(actions, isRunning),
    ...(hasDurationMs ? { totalDurationMs: summedMs } : {}),
    stateDelta,
    resultPreview: extractResultPayload(resultAction),
    ...(outputKeys && outputKeys.length > 0 ? { outputKeys } : {}),
    ...(outputTruncated ? { outputTruncated } : {}),
    ...(isFailed ? { errorPhase, errorMessage: formatCodeErrorMessage(errorPhase, rawErrMsg) } : {}),
    phases: enrichedPhases,
    debugProof: debugAction?.toolMeta?.['code_debug_v1'],
    debugAction,
    resultAction,
    rawActions: actions,
    createdAt: first.created_at,
    endedAt: actions.at(-1)?.ended_at ?? actions.at(-1)?.timestamp,
  };
}

export interface CodeNodeClusterResult {
  /** Map from the FIRST action of each grouped Code node to its `GroupedCodeNode`. */
  readonly groupedByFirstAction: ReadonlyMap<ToolActionDraft, GroupedCodeNode>;
  /** All subsequent actions folded into an earlier `GroupedCodeNode` (skip at their index). */
  readonly foldedActions: ReadonlySet<ToolActionDraft>;
}

/**
 * Pure presentation-layer grouping that collapses `code_lifecycle_v1` phases
 * (`preparation`/`hydration`/`execution`) + sibling `code_result_v1` + sibling
 * `code_debug_v1` into ONE logical `GroupedCodeNode` anchored at the first
 * action's chronological position. Leaves the input array untouched.
 */
export function groupCodeNodeActions(actions: readonly ToolActionDraft[]): CodeNodeClusterResult {
  const clusters: { id: string; scope: string; nodeId: string; activationId?: string | undefined; actions: ToolActionDraft[]; metas: ParsedCodeActionMeta[] }[] = [];
  const byActivation = new Map<string, number>();
  const openByScopeNode = new Map<string, number>();

  for (const action of actions) {
    if (!isCodePipelineAction(action)) continue;
    const parsed = parseCodeActionMeta(action);
    const actKey = parsed.activationId ? `${parsed.scope}::${parsed.nodeId}::${parsed.activationId}` : undefined;
    const scopeNodeKey = `${parsed.scope}::${parsed.nodeId}`;

    let clusterIdx = actKey !== undefined ? byActivation.get(actKey) : undefined;
    if (clusterIdx === undefined) {
      const existingIdx = openByScopeNode.get(scopeNodeKey);
      if (existingIdx !== undefined) {
        const existing = clusters[existingIdx]!;
        const alreadyHasPrep = existing.metas.some((m) => m.phase === 'preparation');
        const startsNewInvocation = parsed.phase === 'preparation' && alreadyHasPrep;
        const incompatibleActivation = Boolean(parsed.activationId && existing.activationId && parsed.activationId !== existing.activationId);
        if (!startsNewInvocation && !incompatibleActivation) {
          clusterIdx = existingIdx;
        }
      }
    }

    if (clusterIdx === undefined) {
      clusterIdx = clusters.length;
      const clusterId = `code-node-${parsed.nodeId}-${parsed.activationId ?? clusterIdx}`;
      clusters.push({ id: clusterId, scope: parsed.scope, nodeId: parsed.nodeId, activationId: parsed.activationId, actions: [], metas: [] });
      openByScopeNode.set(scopeNodeKey, clusterIdx);
    }
    const target = clusters[clusterIdx]!;
    if (!target.activationId && parsed.activationId) target.activationId = parsed.activationId;
    if (actKey !== undefined) byActivation.set(actKey, clusterIdx);
    target.actions.push(action);
    target.metas.push(parsed);
  }

  for (const action of actions) {
    if (!isCodeDebugOnlyAction(action)) continue;
    const parsed = parseCodeActionMeta(action);
    const match = clusters.find(
      (cluster) =>
        cluster.scope === parsed.scope &&
        cluster.nodeId === parsed.nodeId &&
        (!parsed.activationId || !cluster.activationId || parsed.activationId === cluster.activationId),
    );
    if (!match) continue;
    match.actions.push(action);
    match.metas.push(parsed);
  }

  const groupedByFirstAction = new Map<ToolActionDraft, GroupedCodeNode>();
  const foldedActions = new Set<ToolActionDraft>();
  for (const cluster of clusters) {
    const grouped = buildGroupedCodeNode(cluster.id, cluster.actions, cluster.metas);
    groupedByFirstAction.set(cluster.actions[0]!, grouped);
    for (let i = 1; i < cluster.actions.length; i++) {
      foldedActions.add(cluster.actions[i]!);
    }
  }
  return { groupedByFirstAction, foldedActions };
}
