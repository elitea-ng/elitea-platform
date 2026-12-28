/**
 * An agent's own memory (ADR-0050 decision 1b, issues 1607 and 1608), over the
 * generated fetchers of the six Memory routes.
 *
 * The generated fetchers resolve the TRANSPORT envelope `{data, status,
 * headers}`, never the body: each call here unwraps it once, so no caller can
 * read a field of the envelope as if it were the answer (#132).
 *
 * What the caller may do comes back with the list (`can_manage`,
 * `can_delete`, `can_approve`); the server decides it per agent (an owner may
 * do everything without the permissions), so the client never derives it from
 * the permission list.
 */
import {
  approveAgentMemory,
  clearAgentMemory,
  deleteAgentMemoryEntry,
  getAgentMemoryEntry,
  listAgentMemory,
  setAgentMemoryOptOut,
  updateAgentMemoryEntry,
} from '@/shared/api/generated/applications/applications';
import type { AgentMemoryEntry, AgentMemoryList, AgentMemoryUpdate, ListAgentMemoryParams } from '@/shared/api/generated/model';
import { type AgentId } from '@elitea/client-core/ids';

function bodyOf<T>(envelope: unknown): T {
  return (envelope as { readonly data: T }).data;
}

/* manifest: agentMemory.list */
export async function fetchAgentMemory(projectId: string, applicationId: AgentId, params: ListAgentMemoryParams): Promise<AgentMemoryList> {
  return bodyOf<AgentMemoryList>(await listAgentMemory(projectId, applicationId, params));
}

/* manifest: agentMemory.get */
export async function fetchAgentMemoryEntry(projectId: string, applicationId: AgentId, entryId: string): Promise<AgentMemoryEntry> {
  return bodyOf<AgentMemoryEntry>(await getAgentMemoryEntry(projectId, applicationId, entryId));
}

/* manifest: agentMemory.update */
export async function changeAgentMemoryEntry(
  projectId: string,
  applicationId: AgentId,
  entryId: string,
  change: AgentMemoryUpdate,
): Promise<AgentMemoryEntry> {
  return bodyOf<AgentMemoryEntry>(await updateAgentMemoryEntry(projectId, applicationId, entryId, change));
}

/* manifest: agentMemory.delete */
export async function forgetAgentMemoryEntry(projectId: string, applicationId: AgentId, entryId: string): Promise<void> {
  await deleteAgentMemoryEntry(projectId, applicationId, entryId);
}

/* manifest: agentMemory.clear */
export async function clearAllAgentMemory(projectId: string, applicationId: AgentId): Promise<number> {
  return bodyOf<{ readonly cleared: number }>(await clearAgentMemory(projectId, applicationId)).cleared;
}

/* manifest: agentMemory.optOut */
export async function setAgentMemoryOptedOut(projectId: string, applicationId: AgentId, optedOut: boolean): Promise<void> {
  await setAgentMemoryOptOut(projectId, applicationId, { opted_out: optedOut });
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
