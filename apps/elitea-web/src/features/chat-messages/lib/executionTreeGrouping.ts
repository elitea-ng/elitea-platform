import type { ExecutionRunNode } from './transcriptRuns.types';

export interface ExecutionTreeMapGroupItem {
  readonly kind: 'map_group';
  readonly id: string;
  readonly label: string;
  readonly workers: readonly ExecutionRunNode[];
}

interface ExecutionTreeRunItem {
  readonly kind: 'run';
  readonly run: ExecutionRunNode;
}

type ExecutionTreeBranchEntry = ExecutionTreeRunItem | ExecutionTreeMapGroupItem;

export interface ExecutionTreeBranchPlan {
  readonly visibleEntries: readonly ExecutionTreeBranchEntry[];
  readonly hiddenCompletedRuns: readonly ExecutionRunNode[];
}

export function isUrgentOrActiveStatus(status: ExecutionRunNode['status']): boolean {
  return status === 'running' || status === 'stopping' || status === 'needs_you' || status === 'failed';
}

/** Groups flat `runs` by effective parent (orphaned parentIds fall back to `null`). */
export function buildChildrenByParent(runs: readonly ExecutionRunNode[]): Map<string | null, ExecutionRunNode[]> {
  const knownIds = new Set(runs.map((run) => run.id));
  const map = new Map<string | null, ExecutionRunNode[]>();
  for (const run of runs) {
    const key = run.parentId && knownIds.has(run.parentId) ? run.parentId : null;
    const list = map.get(key) ?? [];
    list.push(run);
    map.set(key, list);
  }
  return map;
}

/** True if `runId` or any descendant is selected, active, waiting, or failed. */
function branchHasFocusOrUrgency(
  runId: string,
  activeRunId: string | undefined,
  childrenByParent: ReadonlyMap<string | null, readonly ExecutionRunNode[]>,
  byId: ReadonlyMap<string, ExecutionRunNode>,
  memo: Map<string, boolean>,
): boolean {
  const cached = memo.get(runId);
  if (cached !== undefined) return cached;
  const run = byId.get(runId);
  if (!run) return false;
  if (run.id === activeRunId || isUrgentOrActiveStatus(run.status)) {
    memo.set(runId, true);
    return true;
  }
  const children = childrenByParent.get(runId) ?? [];
  const hit = children.some((child) => branchHasFocusOrUrgency(child.id, activeRunId, childrenByParent, byId, memo));
  memo.set(runId, hit);
  return hit;
}

/**
 * Computes V4 depth-grouped entries for one parent:
 * - Always keeps Root (`tier === 0`) and Tier 1 (`tier === 1`) visible.
 * - Groups contiguous Map workers under one summary entry (`map_group`).
 * - Collapses completed/stopped `tier >= 2` children (whose branches hold no
 *   active/needs_you/failed/selected run) behind `hiddenCompletedRuns`.
 */
export function buildBranchPlan(
  parentId: string | null,
  childrenByParent: ReadonlyMap<string | null, readonly ExecutionRunNode[]>,
  byId: ReadonlyMap<string, ExecutionRunNode>,
  activeRunId: string | undefined,
  focusMemo: Map<string, boolean>,
): ExecutionTreeBranchPlan {
  const siblings = childrenByParent.get(parentId) ?? [];
  const visibleEntries: ExecutionTreeBranchEntry[] = [];
  const hiddenCompletedRuns: ExecutionRunNode[] = [];

  for (let i = 0; i < siblings.length;) {
    const current = siblings[i]!;
    if (current.mapGroupKey) {
      const workers: ExecutionRunNode[] = [current];
      let next = i + 1;
      while (next < siblings.length && siblings[next]!.mapGroupKey === current.mapGroupKey) {
        workers.push(siblings[next]!);
        next += 1;
      }
      visibleEntries.push({
        kind: 'map_group',
        id: `${parentId ?? 'root'}-map-${current.mapGroupKey}-${i}`,
        label: current.name,
        workers,
      });
      i = next;
      continue;
    }

    const keepVisible =
      current.tier <= 1 ||
      parentId === null ||
      branchHasFocusOrUrgency(current.id, activeRunId, childrenByParent, byId, focusMemo);

    if (keepVisible) {
      visibleEntries.push({ kind: 'run', run: current });
    } else {
      hiddenCompletedRuns.push(current);
    }
    i += 1;
  }

  return { visibleEntries, hiddenCompletedRuns };
}
