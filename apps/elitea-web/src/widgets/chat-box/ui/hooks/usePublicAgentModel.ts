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
import { useCallback, useEffect, useMemo, useState } from 'react';

import { isPublicProject } from '@/entities/project';
import { useUpdateParticipantLlmSettingsMutation } from '@/entities/participant';
import { getConfig } from '@/shared/config';
import { t } from '@/shared/i18n';

import { isApplicationParticipant } from './useChatBoxSend.helpers';

interface ParticipantRow {
  readonly id?: string | number;
  readonly entity_meta?: { readonly project_id?: unknown } | null;
  readonly entity_settings?: Readonly<Record<string, unknown>> | null;
}

export interface PublicAgentModel {
  readonly settings?: Readonly<Record<string, unknown>>;
  readonly onSetSettings?: (settings: Readonly<Record<string, unknown>>) => void;
  /** Clears the choice: the agent goes back to its own model. Public agents only. */
  readonly onReset?: () => void;
  /** Why the last choice was not saved; undefined otherwise. */
  readonly error?: string | undefined;
  readonly clearError?: () => void;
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

/** What the picker shows: the stored choice, else the model the agent runs on (its version's own settings). */
export function shownModelSettings(row: ParticipantRow, versionDetails: unknown): Readonly<Record<string, unknown>> {
  const stored = participantModelSettings(row);
  if (typeof stored['model_name'] === 'string' && stored['model_name'] !== '') return stored;
  const own = (versionDetails as { readonly llm_settings?: unknown } | null | undefined)?.llm_settings;
  return own !== null && typeof own === 'object' && !Array.isArray(own) ? own as Readonly<Record<string, unknown>> : stored;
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
  /** The target's fetched `version_details` (its own model), or undefined. */
  readonly versionDetails: unknown;
  /** The person's chat model, used for every other target. */
  readonly fallback: PublicAgentModel | undefined;
}): PublicAgentModel {
  const { projectId, conversationId, target, versionDetails, fallback } = params;
  const row = useMemo(() => publicAgentRow(target, publicProjectId()), [target]);
  const { mutate } = useUpdateParticipantLlmSettingsMutation();
  // The pick shows at once; the stored row replaces it once the refetch lands.
  const [pending, setPending] = useState<Readonly<Record<string, unknown>> | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const storedKey = row === undefined ? '' : JSON.stringify(participantModelSettings(row));
  useEffect(() => setPending(undefined), [storedKey]);
  const write = useCallback(
    (llmSettings: Readonly<Record<string, unknown>>) => {
      if (row?.id === undefined || projectId === undefined || conversationId === undefined) return;
      // A reset shows the agent's own model, which `shownModelSettings` already gives.
      setPending(Object.keys(llmSettings).length > 0 ? llmSettings : undefined);
      mutate(
        {
          projectId,
          conversationId: String(conversationId),
          participantId: String(row.id),
          currentEntitySettings: otherEntitySettings(row),
          llm_settings: llmSettings,
        },
        {
          onError: () => {
            setPending(undefined);
            setError(t('widgets.chatBox.publicAgentModel.saveFailed', 'The model for this agent was not saved. Try again.'));
          },
        },
      );
    },
    [row, projectId, conversationId, mutate],
  );
  const onSetSettings = useCallback(
    (settings: Readonly<Record<string, unknown>>) => {
      if (row !== undefined) write({ ...shownModelSettings(row, versionDetails), ...settings });
    },
    [row, versionDetails, write],
  );
  const onReset = useCallback(() => write({}), [write]);
  const clearError = useCallback(() => setError(undefined), []);
  return useMemo(
    () => (row === undefined
      ? (fallback ?? NO_MODEL)
      : { settings: pending ?? shownModelSettings(row, versionDetails), onSetSettings, onReset, error, clearError }),
    [row, versionDetails, pending, onSetSettings, onReset, error, clearError, fallback],
  );
}
