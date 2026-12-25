/**
 * The platform's run caps at the agent's risk tier (issue 3137,
 * `getAgentRunCaps`): what the Run caps fields may not exceed. Optional by
 * design — without the read permission (403), on a deployment with no
 * database (503) or before the route exists, the fields keep the contract's
 * own limits and the save's 422 RUN_CAP_ABOVE_TIER names the cap.
 *
 * An agent that is not saved yet has no id: its tier is the one of a new agent
 * (`getNewAgentRunCaps`), the tier an imported agent is checked against.
 */
import { useQuery, type UseQueryResult } from '@tanstack/react-query';

import { getAgentRunCaps, getGetAgentRunCapsQueryKey, getGetNewAgentRunCapsQueryKey, getNewAgentRunCaps } from '@/shared/api/generated/settings/settings';
import type { AgentRunCaps } from '@/shared/api/generated/model';
import { type AgentId } from '@elitea/client-core/ids';

/* manifest: settings.getAgentRunCaps */
async function fetchTierRunCaps(projectId: string, applicationId: AgentId | undefined): Promise<AgentRunCaps> {
  const answer = applicationId === undefined ? await getNewAgentRunCaps(projectId) : await getAgentRunCaps(projectId, applicationId);
  return (answer as unknown as { readonly data: AgentRunCaps }).data;
}

export function useTierRunCaps(projectId: string | undefined, applicationId: AgentId | undefined): UseQueryResult<AgentRunCaps> {
  const project = projectId ?? '';
  return useQuery<AgentRunCaps>({
    queryKey: applicationId === undefined ? getGetNewAgentRunCapsQueryKey(project) : getGetAgentRunCapsQueryKey(project, applicationId),
    queryFn: () => fetchTierRunCaps(project, applicationId),
    enabled: project !== '',
    retry: false,
    staleTime: 60_000,
  });
}
