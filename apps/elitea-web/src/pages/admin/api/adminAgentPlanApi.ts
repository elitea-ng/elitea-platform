/**
 * REST client of the page of an agent's plan (ADR-0064 section 5, issue 3821).
 * The routes are in `v2.yaml` (`getAgentPlan`, `confirmAgentPlan`,
 * `applyAgentPlan`, `discardAgentPlan`), so the calls come from orval.
 *
 * Every rule is the server's: whose plan it is, what it asks of its person
 * (`decision`), and whether the typed name is right. The page sends the `digest`
 * of the plan it showed, so a plan that changed in between is refused.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  applyAgentPlan,
  confirmAgentPlan,
  discardAgentPlan,
  getAgentPlan,
  getGetAgentPlanQueryKey,
} from '@/shared/api/generated/admin/admin';
import type { AgentPlan } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

import { reasonFields, type AdminReason } from '../adminDangerousAction';
import { bodyOf } from './adminBreakGlassApi';

/** How often a plan that is being applied is read again. */
const APPLYING_POLL_MS = 2000;

export function useAgentPlan(planId: string) {
  return useQuery({
    queryKey: getGetAgentPlanQueryKey(planId),
    queryFn: async (): Promise<AgentPlan> => bodyOf(await getAgentPlan(planId), 200),
    retry: false,
    refetchInterval: (query) => (query.state.data?.state === 'applying' ? APPLYING_POLL_MS : false),
  });
}

/** What the person decided, on the plan they saw. */
export interface AgentPlanDecision {
  readonly digest: string;
  readonly typedName: string;
  readonly reason: AdminReason;
}

/** Each write answers the plan, which replaces the page's copy. */
function usePlanWrite<T>(planId: string, write: (input: T) => Promise<AgentPlan>) {
  const queryClient = useQueryClient();
  const queryKey = getGetAgentPlanQueryKey(planId);
  return useMutation({
    mutationFn: write,
    onSuccess: (plan) => queryClient.setQueryData(queryKey, plan),
    // The plan may have ended or changed: the page shows it as it is now.
    onError: () => queryClient.invalidateQueries({ queryKey }),
  });
}

export function useConfirmAgentPlan(planId: string) {
  return usePlanWrite(planId, async ({ digest, typedName, reason }: AgentPlanDecision) =>
    bodyOf(
      await confirmAgentPlan(planId, {
        digest,
        typed_name: typedName,
        ...reasonFields('POST /api/v2/admin/plans/{planID}/confirm', reason),
      }),
      200,
    ),
  );
}

export function useApplyAgentPlan(planId: string) {
  return usePlanWrite(planId, async ({ digest, typedName, reason }: AgentPlanDecision) =>
    bodyOf(
      await applyAgentPlan(planId, {
        digest,
        typed_name: typedName,
        ...reasonFields('POST /api/v2/admin/plans/{planID}/apply', reason),
      }),
      200,
    ),
  );
}

export function useDiscardAgentPlan(planId: string) {
  return usePlanWrite(planId, async () => bodyOf(await discardAgentPlan(planId), 200));
}

/** The server's sentence for a refusal, or a generic one. */
export function agentPlanFailure(error: unknown): string {
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const body = error.failure.body;
    const message = typeof body === 'object' && body !== null ? (body as { error?: unknown }).error : undefined;
    if (typeof message === 'string' && message !== '') return message;
  }
  return t('pages.admin.agentPlan.failed', 'The plan could not be read or changed. Try again.');
}
