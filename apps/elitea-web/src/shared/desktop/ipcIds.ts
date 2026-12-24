import { wireId, type AgentId, type ProjectId, type VersionId } from '@elitea/client-core/ids';

/**
 * The host (Rust) reads these ids as whole numbers and refuses text. A client holds an id as an
 * opaque value, so the three ids of a turn or a prewarm are turned into today's wire form here, at
 * the one place the call is made. Delete this file with `wireId`.
 */
interface TurnIds {
  project_id: ProjectId;
  application_id: AgentId;
  version_id: VersionId;
}

export function idsOnTheWire<T extends TurnIds>(request: T): T {
  return { ...request, project_id: wireId(request.project_id), application_id: wireId(request.application_id), version_id: wireId(request.version_id) };
}

/** `agent_turn_start`: the ids above, and the application id of each per-agent model choice. */
export function startWire<T extends TurnIds & { agent_models?: { application_id: AgentId }[] | undefined }>(request: T): T {
  const wired = idsOnTheWire(request);
  return request.agent_models === undefined
    ? wired
    : { ...wired, agent_models: request.agent_models.map((entry) => ({ ...entry, application_id: wireId(entry.application_id) })) };
}
