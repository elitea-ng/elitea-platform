/**
 * REST client of the credential slot of a plan step (ADR-0064 section 6, issue
 * 3824). The routes are in `v2.yaml`, so the calls come from orval.
 *
 * The secret goes out in one request body and is nowhere else: the server never
 * answers it, the page resets the mutation once it is stored, and a refusal that
 * asks for a new sign-in keeps nothing in storage.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  emptyAgentPlanSlot,
  fillAgentPlanSlot,
  getAgentPlanSlot,
  getGetAgentPlanQueryKey,
  getGetAgentPlanSlotQueryKey,
} from '@/shared/api/generated/admin/admin';
import type { AgentPlanSlotPage, AgentPlanSlotRequest } from '@/shared/api/generated/model';

import { bodyOf } from './adminBreakGlassApi';

export function useAgentPlanSlot(planId: string, step: number) {
  return useQuery({
    queryKey: getGetAgentPlanSlotQueryKey(planId, step),
    queryFn: async (): Promise<AgentPlanSlotPage> => bodyOf(await getAgentPlanSlot(planId, step), 200),
    retry: false,
  });
}

/** Each write answers the slot, which replaces the page's copy; the plan is read again. */
function useSlotWrite<T>(planId: string, step: number, write: (input: T) => Promise<AgentPlanSlotPage>) {
  const queryClient = useQueryClient();
  const queryKey = getGetAgentPlanSlotQueryKey(planId, step);
  return useMutation({
    mutationFn: write,
    gcTime: 0,
    onSuccess: async (page) => {
      queryClient.setQueryData(queryKey, page);
      await queryClient.invalidateQueries({ queryKey: getGetAgentPlanQueryKey(planId), exact: true });
    },
  });
}

export function useFillAgentPlanSlot(planId: string, step: number) {
  return useSlotWrite(planId, step, async (input: AgentPlanSlotRequest) =>
    bodyOf(await fillAgentPlanSlot(planId, step, input), 200),
  );
}

export function useEmptyAgentPlanSlot(planId: string, step: number) {
  return useSlotWrite(planId, step, async () => bodyOf(await emptyAgentPlanSlot(planId, step), 200));
}
