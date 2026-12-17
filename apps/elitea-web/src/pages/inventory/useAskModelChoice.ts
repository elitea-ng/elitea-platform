/**
 * Which model the Inventory Ask panel answers with (#3971).
 *
 * THE OPTIONS ARE "Default (toolkit)" AND THE USER'S CATALOGUE: the same
 * model list the chat composer offers for the project (`useListModelsQuery`
 * with the shared models), so a user can ask with any model they could chat
 * with. "Default" sends no `llm_model`, and the toolkit's own model answers.
 *
 * THE CHOICE LASTS THE SESSION, per toolkit: kept in session storage, so a
 * reload keeps it and another browser does not inherit it.
 */
import { useCallback, useMemo, useState } from 'react';

import { useListModelsQuery } from '@/shared/api/configurationsApi';
import { t } from '@/shared/i18n';
import { createStorage } from '@/shared/lib/storage';
import { toLlmModel, type LLMModel } from '@/widgets/llm-model-selector';

/** The id of the "Default (toolkit)" row; no catalogue model can have it. */
export const TOOLKIT_DEFAULT_ID = '__inventory_toolkit_default__';

/** The model's name without its provider path, as the picker shows it. */
function shortName(name: string): string {
  return name.slice(name.lastIndexOf('/') + 1);
}

export interface AskModelChoice {
  readonly models: readonly LLMModel[];
  readonly selected: LLMModel;
  /** What `useInventoryAsk` sends as `llm_model`; '' for the toolkit default. */
  readonly value: string;
  readonly onSelect: (model: LLMModel) => void;
}

export function useAskModelChoice(projectId: string, toolkitId: string, toolkitModel: string): AskModelChoice {
  const storage = useMemo(() => createStorage('session'), []);
  const key = `inventory.askModel.${projectId}.${toolkitId}`;
  // The choice is the KEY's: on another toolkit (same page instance, new
  // route param) the state of the last one is not this one's, so it is read
  // from storage again instead of shown under the new toolkit.
  const [choice, setChoice] = useState(() => ({ key, value: storage.get(key) ?? '' }));
  const value = choice.key === key ? choice.value : (storage.get(key) ?? '');
  const catalogue = useListModelsQuery({ projectId, include_shared: true }, { enabled: projectId !== '' });

  const fallback = useMemo<LLMModel>(
    () => ({
      id: TOOLKIT_DEFAULT_ID,
      name: '',
      display_name:
        toolkitModel === ''
          ? t('inventory.ask.modelDefaultNone', 'Default (toolkit)')
          : t('inventory.ask.modelDefault', 'Default ({{model}})', { model: shortName(toolkitModel) }),
    }),
    [toolkitModel],
  );
  const models = useMemo(
    () => [fallback, ...(catalogue.data?.items ?? []).map(toLlmModel)],
    [fallback, catalogue.data],
  );
  const selected = value === '' ? fallback : (models.find((model) => model.name === value) ?? { id: value, name: value });

  const onSelect = useCallback(
    (model: LLMModel) => {
      const next = model.id === TOOLKIT_DEFAULT_ID ? '' : model.name;
      setChoice({ key, value: next });
      if (next === '') storage.remove(key);
      else storage.set(key, next);
    },
    [storage, key],
  );

  return { models, selected, value, onSelect };
}
