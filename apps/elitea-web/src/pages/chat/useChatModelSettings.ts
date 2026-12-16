/**
 * Conversation-scoped model and execution-loop settings for the regular chat
 * surface. The provider settings live on the signed-in user's participant;
 * `steps_limit` lives in conversation metadata because it bounds the agent
 * loop rather than one model request.
 */
import { useCallback, useEffect, useMemo, useState } from 'react';

import { conversationApi } from '@/entities/conversation';
import { useUpdateParticipantSettingsMutation } from '@/entities/participant';
import { useListModelsQuery, type ConfigModel } from '@/shared/api/configurationsApi';
import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { DEFAULT_MAX_TOKENS, DEFAULT_STEPS_LIMIT, DEFAULT_TEMPERATURE } from '@/shared/lib/constants';
import { isSamplingRestrictedModel } from '@/shared/lib/prompt-payload';
import type { ChatBoxProps } from '@/widgets/chat-box';

type ActiveConversation = NonNullable<ChatBoxProps['conversation']>['active'];

interface ParticipantWire {
  readonly id?: string | number;
  readonly entity_name?: unknown;
  readonly entity_meta?: Readonly<Record<string, unknown>>;
  readonly entity_settings?: Readonly<Record<string, unknown>>;
}

const EMPTY_MODEL_SETTINGS: Readonly<Record<string, unknown>> = Object.freeze({});

export interface UseChatModelSettingsParams {
  readonly activeConversation: ActiveConversation;
  readonly projectId: string | number | undefined;
  readonly userId: string | undefined;
  readonly onError?: (message: string) => void;
}

export interface UseChatModelSettingsResult {
  readonly settings: Readonly<Record<string, unknown>>;
  readonly onSetSettings: (settings: Readonly<Record<string, unknown>>) => void;
  readonly error: string | undefined;
  readonly clearError: () => void;
}

function participantsOf(conversation: ActiveConversation): readonly ParticipantWire[] {
  return (conversation?.participants ?? []) as readonly ParticipantWire[];
}

function isUserParticipant(participant: ParticipantWire, userId: string | undefined): boolean {
  const entityUserId = participant.entity_meta?.['id'];
  const comparableId = typeof entityUserId === 'string' || typeof entityUserId === 'number'
    ? String(entityUserId)
    : undefined;
  return participant.entity_name === 'user' && comparableId !== undefined && userId !== undefined && comparableId === userId;
}

function userParticipant(conversation: ActiveConversation, userId: string | undefined): ParticipantWire | undefined {
  return participantsOf(conversation).find((participant) => isUserParticipant(participant, userId));
}

function savedModelSettings(conversation: ActiveConversation, userId: string | undefined): Readonly<Record<string, unknown>> {
  const author = userParticipant(conversation, userId);
  const dummy = participantsOf(conversation).find((participant) => participant.entity_name === 'dummy');
  const settings = author?.entity_settings?.['llm_settings'] ?? dummy?.entity_settings?.['llm_settings'];
  return settings && typeof settings === 'object' && !Array.isArray(settings)
    ? settings as Readonly<Record<string, unknown>>
    : EMPTY_MODEL_SETTINGS;
}

function positiveProjectId(value: unknown): number | undefined {
  const parsed = Number(value);
  return Number.isInteger(parsed) && parsed > 0 ? parsed : undefined;
}

/**
 * The modal's starting values.
 *
 * `model_project_id` comes from the saved settings ONLY. A chat with no saved
 * model runs on the implied default, and that default is often a model SHARED
 * from another project (project 1). Defaulting the id to the CURRENT project
 * made the picker look for the shared default in the wrong project: it showed
 * "None", and the turn asked the current project for a model it does not have
 * (UI-PD-2). The send path now takes the project from the resolved default
 * model instead (`resolveSendLlmSettings`).
 */
interface ResolvedCatalogModel {
  readonly resolved: ConfigModel | undefined;
  readonly retired: boolean;
}

function resolveCatalogModel(
  items: readonly ConfigModel[],
  persisted: Readonly<Record<string, unknown>>,
  projectId: string | number | undefined,
): ResolvedCatalogModel {
  if (items.length === 0) return { resolved: undefined, retired: false };
  const configuredName = persisted['model_name'];
  const defaultModel = items.find((m) => m.default) ?? items[0];
  if (typeof configuredName !== 'string' || configuredName === '') {
    return { resolved: defaultModel, retired: false };
  }
  const configuredProject = persisted['model_project_id'];
  const named = items.filter((m) => m.name === configuredName);
  if (named.length === 0) {
    return { resolved: defaultModel, retired: true };
  }
  if (configuredProject != null && (typeof configuredProject === 'string' || typeof configuredProject === 'number')) {
    return { resolved: named.find((m) => String(m.project_id) === String(configuredProject)), retired: false };
  }
  const own = projectId === undefined ? undefined : named.find((m) => String(m.project_id) === String(projectId));
  return { resolved: own ?? named[0], retired: false };
}

function withoutKeys(
  record: Readonly<Record<string, unknown>>,
  keys: readonly string[],
): Record<string, unknown> {
  const copy: Record<string, unknown> = { ...record };
  for (const key of keys) delete copy[key];
  return copy;
}

function hasNonEmptyReasoningEffort(settings: Readonly<Record<string, unknown>>): boolean {
  const effort = settings['reasoning_effort'];
  return typeof effort === 'string' && effort !== '';
}

function applyRetiredModelFallback(
  persisted: Readonly<Record<string, unknown>>,
  catalogLookup: ResolvedCatalogModel,
): Record<string, unknown> {
  if (!catalogLookup.retired || !catalogLookup.resolved) return { ...persisted };
  const fallbackProject = positiveProjectId(catalogLookup.resolved.project_id);
  const fallbackRestrictsTemperature =
    Boolean(catalogLookup.resolved['supports_reasoning']) || isSamplingRestrictedModel(catalogLookup.resolved.name);
  const effective = withoutKeys(persisted, [
    'model_project_id',
    ...(fallbackRestrictsTemperature ? [] : ['reasoning_effort']),
  ]);
  effective['model_name'] = catalogLookup.resolved.name;
  if (fallbackProject !== undefined) effective['model_project_id'] = fallbackProject;
  if (fallbackRestrictsTemperature && persisted['temperature'] != null) effective['temperature'] = null;
  return effective;
}

function shouldSuppressTemperature(
  effective: Readonly<Record<string, unknown>>,
  resolved: ConfigModel | undefined,
): boolean {
  const activeModelName = typeof effective['model_name'] === 'string'
    ? effective['model_name']
    : (resolved?.name ?? '');
  return Boolean(resolved?.['supports_reasoning'])
    || hasNonEmptyReasoningEffort(effective)
    || isSamplingRestrictedModel(activeModelName);
}

/** `off`, or the older spelling `none`: the efforts that think on no step. */
function isOffEffort(effort: unknown): boolean {
  return effort === 'off' || effort === 'none';
}

/**
 * The server refuses a temperature beside any reasoning effort but `off` (or
 * the older `none`) (participant_settings.go: "temperature is not allowed
 * together with reasoning_effort"). The settings dialog sends its whole form,
 * and a chat seeded before the switch still carries the default temperature,
 * so a merge kept both and every Apply failed with 400 (issue 3690). The
 * effort wins and the temperature goes out as null. Back on `off`, a
 * temperature this rule removed comes back as the default, so the chat does
 * not lose its sampling temperature for good.
 */
function reconcileTemperature(settings: Readonly<Record<string, unknown>>): Readonly<Record<string, unknown>> {
  if (!hasNonEmptyReasoningEffort(settings)) return settings;
  const off = isOffEffort(settings['reasoning_effort']);
  if (off && settings['temperature'] === null) return { ...settings, temperature: DEFAULT_TEMPERATURE };
  if (off || settings['temperature'] == null) return settings;
  return { ...settings, temperature: null };
}

function initialSettings(
  persisted: Readonly<Record<string, unknown>>,
  conversationMeta: Readonly<Record<string, unknown>> | undefined,
  catalogLookup: ResolvedCatalogModel,
): Readonly<Record<string, unknown>> {
  const effective = applyRetiredModelFallback(persisted, catalogLookup);
  const isReasoning = Boolean(catalogLookup.resolved?.['supports_reasoning']) || hasNonEmptyReasoningEffort(effective);
  const suppressTemperature = shouldSuppressTemperature(effective, catalogLookup.resolved);
  const base = !catalogLookup.retired && isReasoning && effective['temperature'] == null
    ? withoutKeys(effective, ['temperature'])
    : effective;
  const modelProjectId = positiveProjectId(base['model_project_id']);
  const stepsLimit = conversationMeta?.['steps_limit'];
  return reconcileTemperature({
    ...base,
    ...(!suppressTemperature ? { temperature: base['temperature'] ?? DEFAULT_TEMPERATURE } : {}),
    max_tokens: base['max_tokens'] ?? DEFAULT_MAX_TOKENS,
    steps_limit: typeof stepsLimit === 'number' ? stepsLimit : DEFAULT_STEPS_LIMIT,
    ...(modelProjectId !== undefined ? { model_project_id: modelProjectId } : {}),
  });
}

function modelSettingsOnly(settings: Readonly<Record<string, unknown>>): Readonly<Record<string, unknown>> {
  const { steps_limit: _stepsLimit, ...modelSettings } = settings;
  const effort = modelSettings['reasoning_effort'];
  if (typeof effort === 'string' && effort !== '' && effort !== 'off' && modelSettings['temperature'] != null) {
    return { ...modelSettings, temperature: null };
  }
  return modelSettings;
}

/** Owns the gear modal's live values and persists Apply to the real backend records. */
export function useChatModelSettings({
  activeConversation,
  projectId,
  userId,
  onError,
}: UseChatModelSettingsParams): UseChatModelSettingsResult {
  const persisted = savedModelSettings(activeConversation, userId);
  const conversationMeta = activeConversation?.meta;
  const { data: modelsData } = useListModelsQuery(
    { projectId: projectId !== undefined ? String(projectId) : '', include_shared: true },
    { enabled: projectId !== undefined },
  );
  const catalogLookup = useMemo(
    () => resolveCatalogModel(modelsData?.items ?? [], persisted, projectId),
    [modelsData?.items, persisted, projectId],
  );
  const seeded = useMemo(
    () => initialSettings(persisted, conversationMeta, catalogLookup),
    [persisted, conversationMeta, catalogLookup],
  );
  const [settings, setSettings] = useState<Readonly<Record<string, unknown>>>(seeded);
  const [error, setError] = useState<string | undefined>(undefined);
  const { mutateAsync: updateParticipantSettings } = useUpdateParticipantSettingsMutation();
  const { mutateAsync: editConversation } = conversationApi.useEdit();

  useEffect(() => {
    setSettings(seeded);
  }, [seeded]);

  const clearError = useCallback(() => setError(undefined), []);

  const persist = useCallback(
    async (next: Readonly<Record<string, unknown>>): Promise<void> => {
      const conversationId = activeConversation?.id;
      if (conversationId === undefined || projectId === undefined) return;

      const author = userParticipant(activeConversation, userId);
      const participantId = author?.id;
      const writes: Promise<unknown>[] = [];
      if (participantId !== undefined) {
        writes.push(updateParticipantSettings({
          projectId,
          conversationId: String(conversationId),
          participantId: String(participantId),
          settings: {
            ...author?.entity_settings,
            llm_settings: modelSettingsOnly(next),
          },
        }));
      }

      const stepsLimit = next['steps_limit'];
      if (typeof stepsLimit === 'number' && Number.isInteger(stepsLimit) && stepsLimit > 0) {
        writes.push(editConversation({
          projectId,
          id: conversationId,
          meta: { ...conversationMeta, steps_limit: stepsLimit },
        }));
      }
      await Promise.all(writes);
    },
    [activeConversation, projectId, userId, updateParticipantSettings, editConversation, conversationMeta],
  );

  const onSetSettings = useCallback(
    (updated: Readonly<Record<string, unknown>>) => {
      const previous = settings;
      const next = reconcileTemperature({ ...previous, ...updated });
      setError(undefined);
      setSettings(next);
      void persist(next).catch((err: unknown) => {
        console.error('[chat] failed to save model settings', err);
        const message = serverErrorMessage(err, 'Failed to save model settings.');
        setSettings((current) => (current === next ? previous : current));
        setError(message);
        onError?.(message);
      });
    },
    [settings, persist, onError],
  );

  return { settings, onSetSettings, error, clearError };
}
