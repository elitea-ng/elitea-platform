import { hasId, sameId, type AgentId } from '@elitea/client-core/ids';

/** Whether a run belongs to another agent than the one the address names. A run without an agent id is not another agent's. */
export function isRunOfOtherAgent(runApplicationId: AgentId | null | undefined, applicationId: AgentId | undefined): boolean {
  return hasId(runApplicationId) && !sameId(runApplicationId, applicationId);
}
