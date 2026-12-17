import { useListToolkits } from '@/shared/api/generated/toolkits/toolkits';
import { toolkitTypeUnavailableReason } from '@/shared/lib/toolkitTypeAvailability';

import { ChatParticipantType } from '../../model/constants';

/**
 * #3982: why a toolkit participant of this chat will be skipped by the agent
 * worker, or `undefined` when it will run (or is not a toolkit).
 *
 * The answer is the toolkit TYPE catalogue's `metadata.unavailable_reason` for
 * the participant's project, the server's one verdict: a type the worker
 * capability does not list (DeepWiki's and Inventory's agent toolkits until the
 * bridge, #3992) carries it, and loses it when the worker learns the type. The
 * catalogue read is shared with every other toolkit surface through the query
 * cache, so one read serves every participant of the project.
 */
export function useToolkitParticipantUnavailableReason(participant: {
  readonly entity_name?: unknown;
  readonly entity_meta?: unknown;
  readonly entity_settings?: unknown;
}): string | undefined {
  const isToolkit = participant.entity_name === ChatParticipantType.Toolkits;
  const meta = (participant.entity_meta ?? {}) as { readonly project_id?: unknown };
  const settings = (participant.entity_settings ?? {}) as { readonly toolkit_type?: unknown };
  const projectId = typeof meta.project_id === 'number' || typeof meta.project_id === 'string' ? String(meta.project_id) : '';
  const toolkitType = typeof settings.toolkit_type === 'string' ? settings.toolkit_type : undefined;
  const query = useListToolkits(projectId, { query: { enabled: isToolkit && projectId !== '' && toolkitType !== undefined } });
  if (!isToolkit) return undefined;
  const schemas = (query.data as { data?: Readonly<Record<string, unknown>> } | undefined)?.data;
  return toolkitTypeUnavailableReason(schemas, toolkitType);
}
