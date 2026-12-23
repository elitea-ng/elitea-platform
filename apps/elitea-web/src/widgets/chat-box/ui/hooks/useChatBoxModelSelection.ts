/**
 * Split out of `ChatBox.tsx` to stay under the file-length/component-props
 * budgets (§3.5) — the LLM model list + selection wiring for the chat
 * input's `LLMModelSelector` slot.
 */
import { useCallback, useMemo } from 'react';

import { useListModelsQuery } from '@/shared/api/configurationsApi';
import { isSamplingRestrictedModel } from '@/shared/lib/prompt-payload';
import { toLlmModel, type LLMModel } from '@/widgets/llm-model-selector';
import type { ProjectId } from '@elitea/client-core/ids';

export interface UseChatBoxModelSelectionParams {
  readonly projectId: ProjectId | undefined;
  /** The saved-or-default model. Its project identifies the implied default when no model is configured (UI-PD-2). */
  readonly selectedModel: { readonly name?: string | undefined; readonly projectId?: ProjectId | undefined } | null | undefined;
  readonly llm?: { readonly settings?: Readonly<Record<string, unknown>>; readonly onSetSettings?: (settings: Readonly<Record<string, unknown>>) => void } | undefined;
  readonly setSelectedModel: (model: { readonly name?: string; readonly projectId?: string; readonly supportsReasoning?: boolean } | null) => void;
}

export interface UseChatBoxModelSelectionResult {
  readonly modelsList: readonly LLMModel[];
  readonly selectedLlmModel: LLMModel | null;
  readonly handleSelectModel: (model: LLMModel) => void;
  /**
   * The project of the model the picker resolved for a configured
   * `model_name` that names no `model_project_id` (legacy rows, other
   * clients). The send path adds it, so the turn runs the model the picker
   * shows. Undefined in every other case.
   */
  readonly configuredModelProjectId: ProjectId | undefined;
  readonly effectiveLlmSettings: Readonly<Record<string, unknown>> | undefined;
}

/** Accept primitive project identities only; absent settings retain ordinary chat selection. */
function matchesModelProject(projectId: ProjectId, configuredProject: unknown): boolean {
  if (configuredProject == null) return true;
  if (typeof configuredProject !== 'string' && typeof configuredProject !== 'number') return false;
  return String(projectId) === String(configuredProject);
}

interface ModelLike {
  readonly name: string;
  readonly project_id: ProjectId;
  readonly default?: boolean;
}

interface ModelSelectionKeys {
  readonly configuredName: unknown;
  readonly configuredProject: unknown;
  readonly chatProjectId: ProjectId | undefined;
  readonly selectedModelName: string | undefined;
  readonly selectedModelProjectId: ProjectId | undefined;
}

function findFallbackModel<T extends ModelLike>(items: readonly T[], keys: ModelSelectionKeys): T | undefined {
  const bySelected = keys.selectedModelName
    ? items.find((m) => m.name === keys.selectedModelName && matchesModelProject(m.project_id, keys.selectedModelProjectId))
    : undefined;
  return bySelected ?? items.find((m) => m.default === true) ?? items[0];
}

/**
 * The model the picker shows.
 *
 * A configured `model_name` with no `model_project_id` names no project. The
 * server resolves such a name in the chat's own project, so prefer that
 * project's model, and fall back to a same-named shared model only when the
 * chat's project has none. When `model_name` is absent from `items` altogether
 * (retired/renamed model), fall back to `selectedModel` / default instead of
 * leaving a blank picker.
 */
function findSelectedModel<T extends ModelLike>(items: readonly T[], keys: ModelSelectionKeys): T | undefined {
  const { configuredName, configuredProject, chatProjectId } = keys;
  const hasConfiguredName = typeof configuredName === 'string' && configuredName !== '';
  if (!hasConfiguredName) {
    // The implied default (no configured model name) lives in ITS OWN project,
    // which is often the shared project 1, not the chat's project (UI-PD-2).
    // Match it on the default model's project; a stray configured project id
    // must not hide it.
    return findFallbackModel(items, keys);
  }
  if (configuredProject != null) {
    const exact = items.find((m) => m.name === configuredName && matchesModelProject(m.project_id, configuredProject));
    if (exact) return exact;
    if (items.some((m) => m.name === configuredName)) return undefined;
    return findFallbackModel(items, keys);
  }
  const named = items.filter((m) => m.name === configuredName);
  if (named.length === 0) {
    return findFallbackModel(items, keys);
  }
  const own = chatProjectId === undefined ? undefined : named.find((m) => String(m.project_id) === String(chatProjectId));
  return own ?? named[0];
}

function positiveProject(value: string | number | undefined): number | undefined {
  const parsed = Number(value);
  return Number.isInteger(parsed) && parsed > 0 ? parsed : undefined;
}

/** The resolved model's project, only for a configured name saved with no project id. */
function configuredProjectOf(configuredName: unknown, configuredProject: unknown, resolved: ModelLike | undefined): number | undefined {
  const hasConfiguredName = typeof configuredName === 'string' && configuredName !== '';
  return hasConfiguredName && configuredProject == null ? positiveProject(resolved?.project_id) : undefined;
}

function resolveEffectiveLlmSettings<T extends ModelLike & { readonly supports_reasoning?: unknown }>(
  rawSettings: Readonly<Record<string, unknown>> | undefined,
  items: readonly T[],
  resolved: T | undefined,
): Readonly<Record<string, unknown>> | undefined {
  if (rawSettings === undefined || items.length === 0 || resolved === undefined) return rawSettings;
  const configuredName = rawSettings['model_name'];
  const hasConfiguredName = typeof configuredName === 'string' && configuredName !== '';
  const isRetired = hasConfiguredName && !items.some((m) => m.name === configuredName);
  const restrictTemperature = Boolean(resolved.supports_reasoning) || isSamplingRestrictedModel(resolved.name);
  const next: Record<string, unknown> = { ...rawSettings };
  delete next['integration_uid'];
  if (isRetired) {
    next['model_name'] = resolved.name;
    const resolvedProject = positiveProject(resolved.project_id);
    if (resolvedProject !== undefined) next['model_project_id'] = resolvedProject;
    else delete next['model_project_id'];
  }
  if (restrictTemperature) {
    if (rawSettings['temperature'] !== undefined) next['temperature'] = null;
  } else {
    delete next['reasoning_effort'];
  }
  return next;
}

export function useChatBoxModelSelection({
  projectId,
  selectedModel,
  setSelectedModel,
  llm,
}: UseChatBoxModelSelectionParams): UseChatBoxModelSelectionResult {
  const { data: modelsData } = useListModelsQuery(
    { projectId: projectId !== undefined ? String(projectId) : '', include_shared: true },
    { enabled: projectId !== undefined },
  );
  const rawItems = useMemo(() => modelsData?.items ?? [], [modelsData]);
  const llmSettings = llm?.settings;
  const modelsList = useMemo(() => rawItems.map(toLlmModel), [rawItems]);
  const configuredName = llmSettings?.['model_name'];
  const configuredProject = llmSettings?.['model_project_id'];
  const selectedModelName = selectedModel?.name;
  const selectedModelProjectId = selectedModel?.projectId;
  const selectedRaw = useMemo(
    () => findSelectedModel(rawItems, {
      configuredName, configuredProject, chatProjectId: projectId, selectedModelName, selectedModelProjectId,
    }),
    [rawItems, selectedModelName, selectedModelProjectId, configuredName, configuredProject, projectId],
  );
  const selectedLlmModel = useMemo(() => (selectedRaw ? toLlmModel(selectedRaw) : null), [selectedRaw]);
  const configuredModelProjectId = configuredProjectOf(configuredName, configuredProject, selectedRaw);
  const effectiveLlmSettings = useMemo(
    () => resolveEffectiveLlmSettings(llmSettings, rawItems, selectedRaw),
    [llmSettings, rawItems, selectedRaw],
  );
  const handleSelectModel = useCallback(
    (model: LLMModel) => {
      const raw = rawItems.find((m) => toLlmModel(m).id === model.id && m.name === model.name);
      if (llm?.onSetSettings) {
        if (raw) {
          const supportsReasoning = Boolean(raw['supports_reasoning']);
          llm.onSetSettings({
            model_name: raw.name,
            model_project_id: raw.project_id,
            ...(supportsReasoning ? { temperature: null } : { reasoning_effort: null }),
          });
        }
        return;
      }
      setSelectedModel(raw ? { name: raw.name, projectId: raw.project_id, supportsReasoning: Boolean(raw['supports_reasoning']) } : { name: model.name });
    },
    [rawItems, setSelectedModel, llm],
  );

  return { modelsList, selectedLlmModel, handleSelectModel, configuredModelProjectId, effectiveLlmSettings };
}
