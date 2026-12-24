/**
 * Refresh the lists a builder write changed (#3744).
 *
 * `+ > Agents`, `+ > Pipelines` and the skills pickers read the applications
 * and skills lists through React Query. A builder call that creates or renames
 * an entity settles in the transcript, not through those queries, so the lists
 * stay as they were until the page reloads. When a finished builder call is
 * seen on the stream, the matching list tags are invalidated.
 *
 * `builder_apply` answers with the entity it wrote; a readable answer that
 * names none (a refusal or a staged proposal) refreshes nothing, and an answer
 * that cannot be read (empty or chunked) refreshes every builder list, which
 * costs a refetch and never leaves a stale list.
 */
import type { QueryClient } from '@tanstack/react-query';

import { getListApplicationsQueryKey } from '@/shared/api/generated/applications/applications';
import { getListSkillsQueryKey } from '@/shared/api/generated/skills/skills';

import { SocketMessageType, type ChatStreamFrame } from './chatStreamFrame';
import { builderEntityOf, isBuilderToolName, type BuilderEntityType } from './builderResult';
import type { ProjectId } from '@elitea/client-core/ids';

function isReadable(output: unknown): boolean {
  if (typeof output === 'string') return output.trim() !== '';
  return typeof output === 'object' && output !== null && Object.keys(output).length > 0;
}

function invalidateFor(client: QueryClient, projectId: string, types: readonly BuilderEntityType[]): void {
  if (types.includes('agent') || types.includes('pipeline')) {
    void client.invalidateQueries({ queryKey: getListApplicationsQueryKey(projectId) });
  }
  if (types.includes('skill')) void client.invalidateQueries({ queryKey: getListSkillsQueryKey(projectId) });
}

/**
 * Invalidate what one settled tool call changed.
 *
 * @returns whether the call was a builder write that was invalidated for
 * (private: the stream reaches it through `invalidateBuilderFrame`, which the lib test drives)
 */
function invalidateBuilderResult(
  client: QueryClient,
  projectId: ProjectId | undefined,
  toolName: unknown,
  toolOutputs: unknown,
): boolean {
  if (projectId === undefined || projectId === '' || !isBuilderToolName(toolName)) return false;
  const entity = builderEntityOf(toolOutputs);
  // An output that can be read and names no entity (a refusal, a staged
  // proposal, a project-context write) changed no list. Only an output this
  // client cannot read (empty, or chunked away) refreshes them all.
  if (entity === undefined && isReadable(toolOutputs)) return true;
  invalidateFor(client, String(projectId), entity === undefined ? ['agent', 'pipeline', 'skill'] : [entity.type]);
  return true;
}

/**
 * The frame-level entry: a settled (not failed) tool call of the stream.
 * Anything else, including a frame of another type, changes nothing.
 */
export function invalidateBuilderFrame(client: QueryClient, projectId: ProjectId | undefined, frame: ChatStreamFrame): boolean {
  if (frame.type !== SocketMessageType.AgentToolEnd) return false;
  const metadata = frame.response_metadata;
  if (metadata?.finish_reason === 'error' || metadata?.['is_error'] === true) return false;
  const output = metadata?.tool_output ?? metadata?.tool_outputs ?? frame.content;
  return invalidateBuilderResult(client, projectId, metadata?.tool_name, output);
}
