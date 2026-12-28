import { type ObjectId } from '@/api/ids';
import { gid, AGENT, PROJECT, VERSION } from '@/test/ids';
/**
 * Wire fixtures for the client contract 1.1 chat reads, shaped after the
 * schemas of services/elitea-main/api/openapi/v2.yaml (as of 06a490427):
 * ApplicationDetail, ConversationParticipant, ParticipantCandidatesPage.
 * Ids of projects, agents and versions are GUIDs (contract 2.0); user and participant ids are numbers. Restated as data.
 */

/** getApplication: an agent whose current version enables `attachments` and `ask_user`. */
export function applicationDetail(id: ObjectId = AGENT, versionId: ObjectId = VERSION, internalTools: string[] = ['attachments', 'ask_user']) {
  return {
    id: id,
    name: 'Approver',
    description: 'Asks before it acts.',
    icon: '',
    owner_id: gid(9),
    created_at: '2026-10-05T09:00:00Z',
    versions: [{ id: versionId, name: 'base', status: 'draft', agent_type: 'react', created_at: '2026-10-05T09:00:00Z', is_default: true }],
    version_details: {
      id: versionId,
      application_id: id,
      name: 'base',
      status: 'draft',
      agent_type: 'react',
      meta: { internal_tools: internalTools, step_limit: 25 },
      tools: [],
    },
  };
}

/** One addConversationParticipants row for an agent. */
export function agentParticipantRow(rowId: number, agentId: ObjectId, versionId: ObjectId, projectId: ObjectId = PROJECT) {
  return {
    id: gid(rowId),
    entity_name: 'application',
    entity_meta: { id: agentId, project_id: projectId },
    entity_settings: { version_id: versionId },
    meta: { name: 'Approver' },
  };
}

/** listParticipantCandidates page. */
export function candidatesPage(rows: { user_id: string; name: string; email?: string; already_participant: boolean }[], next: string | null = null) {
  return { rows, has_more: next !== null, next_cursor: next };
}
