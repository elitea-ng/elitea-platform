/**
 * The composer's model picker for a PUBLISHED agent of the public project
 * (#3580): it reads and writes that agent participant's own model choice in
 * this conversation (`entity_settings.llm_settings`), not the person's chat
 * model.
 *
 * Try in chat opens a conversation whose only participant is the public agent.
 * No participant is picked, so the composer showed its model picker, and a
 * choice there wrote the person's chat model, which an agent turn never reads:
 * the picker showed the new model and the reply came from the agent's own.
 * The legacy client wrote the choice onto the agent participant, and the
 * server runs a published agent's turn on it. An agent of the person's own
 * project keeps its model: this hook returns `fallback` (the person's chat
 * model) and the picker keeps its chat-model behaviour.
 */
import { useCallback, useMemo } from 'react';

import { isPublicProject } from '@/entities/project';
import { useUpdateParticipantLlmSettingsMutation } from '@/entities/participant';
import { getConfig } from '@/shared/config';

import { isApplicationParticipant } from './useChatBoxSend.helpers';

interface ParticipantRow {
  readonly id?: string | number;
  readonly entity_meta?: { readonly project_id?: unknown } | null;
  readonly entity_settings?: Readonly<Record<string, unknown>> | null;
}

export interface PublicAgentModel {
  readonly settings?: Readonly<Record<string, unknown>>;
  readonly onSetSettings?: (settings: Readonly<Record<string, unknown>>) => void;
}

/** No chat model and no setter: what the composer had with no `llm` prop. */
const NO_MODEL: PublicAgentModel = {};

function publicProjectId(): string {
  const result = getConfig();
  return result.status === 'ok' ? result.config.vite_public_project_id : '';
}

/** The target row when it is an agent or pipeline of the public project; undefined otherwise. */
export function publicAgentRow(target: unknown, publicId: string): ParticipantRow | undefined {
  if (!isApplicationParticipant(target)) return undefined;
  const row = target as ParticipantRow;
  if (typeof row.id !== 'string' && typeof row.id !== 'number') return undefined;
  const projectId = row.entity_meta?.project_id;
  if ((typeof projectId !== 'string' && typeof projectId !== 'number') || publicId === '') return undefined;
  return isPublicProject(projectId, publicId) ? row : undefined;
}

/** The participant's stored model choice, `{}` with none. */
export function participantModelSettings(row: ParticipantRow): Readonly<Record<string, unknown>> {
  const settings = row.entity_settings?.['llm_settings'];
  return settings !== null && typeof settings === 'object' && !Array.isArray(settings)
    ? settings as Readonly<Record<string, unknown>>
    : {};
}

/** The rest of the participant's `entity_settings`: the write replaces the whole object, so they ride along. */
function otherEntitySettings(row: ParticipantRow): Record<string, unknown> {
  const rest: Record<string, unknown> = { ...row.entity_settings };
  delete rest['llm_settings'];
  return rest;
}

export function usePublicAgentModel(params: {
  readonly projectId: string | number | undefined;
  readonly conversationId: string | number | undefined;
  readonly target: unknown;
  /** The person's chat model, used for every other target. */
  readonly fallback: PublicAgentModel | undefined;
}): PublicAgentModel {
  const { projectId, conversationId, target, fallback } = params;
  const row = useMemo(() => publicAgentRow(target, publicProjectId()), [target]);
  const { mutate } = useUpdateParticipantLlmSettingsMutation();
  const onSetSettings = useCallback(
    (settings: Readonly<Record<string, unknown>>) => {
      if (row?.id === undefined || projectId === undefined || conversationId === undefined) return;
      mutate({
        projectId,
        conversationId: String(conversationId),
        participantId: String(row.id),
        currentEntitySettings: otherEntitySettings(row),
        llm_settings: { ...participantModelSettings(row), ...settings },
      });
    },
    [row, projectId, conversationId, mutate],
  );
  return useMemo(
    () => (row === undefined ? (fallback ?? NO_MODEL) : { settings: participantModelSettings(row), onSetSettings }),
    [row, onSetSettings, fallback],
  );
}
