/**
 * "Approve all" of the memory of one agent. It lives here, below the features,
 * because both the memory of an agent and the restore of a project backup use it.
 */
import { approveAgentMemory } from '@/shared/api/generated/applications/applications';
import { type AgentId } from '@elitea/client-core/ids';

function bodyOf<T>(envelope: unknown): T {
  return (envelope as { readonly data: T }).data;
}

/** Most calls of one approval: each approves at most 200 entries, and the loop stops here whatever the server says. */
const APPROVE_ROUNDS_MAX = 50;

/**
 * Approves the pending entries of one agent that the caller may approve. The
 * server takes at most 200 entries in one transaction and says `more` when
 * some are left, so the call is repeated. `restoreId` limits it to the entries
 * one restore wrote.
 */
/* manifest: agentMemory.approveAll */
export async function approveAllAgentMemory(projectId: string, applicationId: AgentId, restoreId?: string): Promise<number> {
  let approved = 0;
  for (let round = 0; round < APPROVE_ROUNDS_MAX; round += 1) {
    const answer = bodyOf<{ readonly approved: number; readonly more: boolean }>(
      await approveAgentMemory(projectId, applicationId, restoreId === undefined ? {} : { restore_id: restoreId }),
    );
    approved += answer.approved;
    if (!answer.more || answer.approved === 0) break;
  }
  return approved;
}
