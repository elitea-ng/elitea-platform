/**
 * The settings form's chat-model picker (issue 3994 L8), composed by the PAGE:
 * it is the model-selector widget's picker (#3971), which `widgets/deepwiki`
 * may not import, so the page builds it and passes it down as a slot.
 *
 * The options are the project's catalogue — the models the chat composer and
 * Inventory Ask offer — and, first, "Engine default", which clears the
 * setting. A value the catalogue does not list is still shown as itself.
 */
import { useMemo } from 'react';

import { useListModelsQuery } from '@/shared/api/configurationsApi';
import { t } from '@/shared/i18n';
import { ComposerModelPicker, toLlmModel, type LLMModel } from '@/widgets/llm-model-selector';
import type { SettingsModelPicker } from '@/widgets/deepwiki';

/** The id of the "Engine default" row; no catalogue model can have it. */
const ENGINE_DEFAULT_ID = '__deepwiki_engine_default__';

function SettingsModelChoice({
  projectId,
  value,
  onChange,
  disabled,
}: {
  readonly projectId: string;
  readonly value: string;
  readonly onChange: (model: string) => void;
  readonly disabled: boolean;
}): React.JSX.Element {
  const catalogue = useListModelsQuery({ projectId, include_shared: true }, { enabled: projectId !== '' });
  const models = useMemo<LLMModel[]>(
    () => [
      { id: ENGINE_DEFAULT_ID, name: '', display_name: t('deepwiki.settings.form.modelDefault', 'Engine default') },
      ...(catalogue.data?.items ?? []).map(toLlmModel),
    ],
    [catalogue.data],
  );
  const selected = value === '' ? models[0] : (models.find((model) => model.name === value) ?? { id: value, name: value });
  return (
    <span data-testid="wiki-settings-llm-model">
      <ComposerModelPicker
        models={models}
        selectedModel={selected}
        disabled={disabled}
        onSelectModel={(model) => {
          onChange(model.id === ENGINE_DEFAULT_ID ? '' : model.name);
        }}
      />
    </span>
  );
}

/** The slot `WikiSettingsForm` renders its chat-model field with, for one project. */
export function settingsModelPicker(projectId: string): SettingsModelPicker {
  return ({ value, onChange, disabled }) => (
    <SettingsModelChoice projectId={projectId} value={value} onChange={onChange} disabled={disabled} />
  );
}
