/**
 * Queries behind the run form's estimate and remaining budget (issue 4136).
 *
 * Both reads have their OWN permission (analytics, and the project budget), so
 * a 403 is a normal answer: a state, not retried and not an error banner.
 */
import { useMemo } from 'react';

import { useQueries, useQuery } from '@tanstack/react-query';

import { getProjectBudget } from '@/shared/api/generated/budgets/budgets';
import type { EvalRun, ProjectBudget } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';

import { budgetRoom, isForbidden, type BudgetRoom } from '../lib/projectBudget';
import { comparableRuns, estimateFrom, type EstimateRequest, type EstimateState } from '../lib/runEstimate';
import { isRunTerminal } from './useEvalRuns';
import { runAnalyticsOptions } from './useRunInsights';

/** The spend is written back per call: a minute is the app shell's own budget interval. */
const BUDGET_REFRESH_MS = 60_000;

export function useRunEstimate(
  projectId: string | undefined,
  runs: readonly EvalRun[] | undefined,
  request: EstimateRequest | undefined,
): EstimateState {
  const candidates = useMemo(
    () => (runs === undefined || request === undefined ? [] : comparableRuns(runs, request)),
    [runs, request],
  );
  const reads = useQueries({ queries: candidates.map((run) => runAnalyticsOptions(projectId, run.id, true)) });
  if (request === undefined) return { kind: 'incomplete' };
  if (runs === undefined) return { kind: 'loading' };
  return estimateFrom(
    request,
    candidates,
    reads.map((read) => ({ status: read.status, forbidden: isForbidden(read.error), analytics: read.data })),
  );
}

export function useBudgetRoom(projectId: string | undefined, runs: readonly EvalRun[] | undefined): BudgetRoom {
  // Part of the key, so the budget is read again when a run ends.
  const settled = (runs ?? []).filter((run) => isRunTerminal(run.status)).length;
  const query = useQuery<ProjectBudget>({
    queryKey: ['evalRuns', projectId ?? '', 'projectBudget', settled],
    queryFn: async () => unwrapBody(await getProjectBudget(projectId ?? '')) as ProjectBudget,
    enabled: projectId !== undefined && projectId !== '' && runs !== undefined,
    // The last figure of the SAME project stays while the next one is read, so
    // a warning does not blink off. A read that fails drops it.
    placeholderData: (previous, previousQuery) => (previousQuery?.queryKey[1] === projectId ? previous : undefined),
    refetchInterval: BUDGET_REFRESH_MS,
    retry: false,
  });
  return budgetRoom(query.data, query.error);
}
