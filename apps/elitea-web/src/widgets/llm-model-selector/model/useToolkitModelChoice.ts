/**
 * Which model a provider toolkit's chat answers with: the Inventory Ask panel
 * (#3971) and the DeepWiki chat (#3990) share it.
 *
 * THE OPTIONS ARE "Default (toolkit)" AND THE USER'S CATALOGUE: the same
 * model list the chat composer offers for the project (`useListModelsQuery`
 * with the shared models), so a user can ask with any model they could chat
 * with. "Default" sends no model, and the toolkit's own model answers.
 *
 * THE CHOICE LASTS THE SESSION, per toolkit: kept in session storage under
 * the caller's `scope`, so a reload keeps it and another browser does not
 * inherit it.
 */
import { useCallback, useMemo, useState } from 'react';

import { useListModelsQuery } from '@/shared/api/configurationsApi';
import { t } from '@/shared/i18n';
import { createStorage } from '@/shared/lib/storage';

import { toLlmModel } from '../lib/toLlmModel';
import type { LLMModel } from '../lib/types';

/** The id of the "Default (toolkit)" row; no catalogue model can have it. */
export const TOOLKIT_DEFAULT_ID = '__toolkit_default_model__';

/** The model's name without its provider path, as the picker shows it. */
function shortName(name: string): string {
  return name.slice(name.lastIndexOf('/') + 1);
}

export interface ToolkitModelChoice {
  readonly models: readonly LLMModel[];
  readonly selected: LLMModel;
  /** The model to send; '' for the toolkit default. */
  readonly value: string;
  readonly onSelect: (model: LLMModel) => void;
}

export interface ToolkitModelChoiceInput {
  /** The storage namespace: one choice per kind of toolkit chat. */
  readonly scope: 'inventory' | 'deepwiki';
  readonly projectId: string;
  readonly toolkitId: string;
  /** The toolkit's own model, named in the default row; '' when it names none. */
  readonly toolkitModel: string;
}

export function useToolkitModelChoice({ scope, projectId, toolkitId, toolkitModel }: ToolkitModelChoiceInput): ToolkitModelChoice {
  const storage = useMemo(() => createStorage('session'), []);
  const key = `${scope}.askModel.${projectId}.${toolkitId}`;
  // The choice is the KEY's: on another toolkit (same page instance, new
  // route param) the state of the last one is not this one's, so it is read
  // from storage again instead of shown under the new toolkit.
  const [choice, setChoice] = useState(() => ({ key, value: storage.get(key) ?? '' }));
  const stored = choice.key === key ? choice.value : (storage.get(key) ?? '');
  const catalogue = useListModelsQuery({ projectId, include_shared: true }, { enabled: projectId !== '' });
  // A remembered model the catalogue no longer lists (an admin removed it)
  // would be refused on every question: the default answers instead.
  const listed = catalogue.data?.items.some((item) => toLlmModel(item).name === stored) ?? false;
  const value = stored !== '' && catalogue.isSuccess && !listed ? '' : stored;

  const fallback = useMemo<LLMModel>(
    () => ({
      id: TOOLKIT_DEFAULT_ID,
      name: '',
      display_name:
        toolkitModel === ''
          ? t('widgets.llmModelSelector.toolkitDefaultNone', 'Default (toolkit)')
          : t('widgets.llmModelSelector.toolkitDefault', 'Default ({{model}})', { model: shortName(toolkitModel) }),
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
