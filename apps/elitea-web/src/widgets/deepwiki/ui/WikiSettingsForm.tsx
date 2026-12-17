/**
 * The settings form (issue 3994 L8): the six settings most toolkits change —
 * repository, branch, chat model, embedding model, planner and skip tests —
 * as fields, above the raw JSON ("Advanced JSON") that holds everything else.
 *
 * NO STATE OF ITS OWN. Each field shows the value the settings document holds
 * (`readCommonSettings`) and hands every change back as a change to the document
 * (`writeCommonSetting`); the panel writes that into the JSON editor, so the
 * two views are one document. While the JSON does not parse there is no
 * document to show, and the fields are disabled until it does.
 *
 * THE CHAT MODEL is picked from the project's catalogue with the model picker
 * the chat and Inventory Ask use (#3971). That picker is another widget's, so
 * the page composes it and passes it in (`modelPicker`); without one, the
 * field is a text box.
 */
import { useMemo } from 'react';

import FormControlLabel from '@mui/material/FormControlLabel';
import Stack from '@mui/material/Stack';
import ToggleButton from '@mui/material/ToggleButton';
import ToggleButtonGroup from '@mui/material/ToggleButtonGroup';
import Typography from '@mui/material/Typography';

import type { ToolkitSettings } from '@/entities/wiki';
import { fieldKeys, readCommonSettings, writeCommonSetting, type PlannerSetting } from '@/features/wiki-settings';
import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { InputBase } from '@/shared/ui/InputBase';

/** The page's model picker for the chat model field: the catalogue's models, the value, the change. */
export type SettingsModelPicker = (props: {
  readonly value: string;
  readonly onChange: (model: string) => void;
  readonly disabled: boolean;
}) => React.ReactNode;

export interface WikiSettingsFormProps {
  /** The parsed document; null while the JSON does not parse. */
  readonly settings: ToolkitSettings | null;
  /**
   * A field's change, as a function of the document: the panel applies it to
   * the editor's LIVE text, which can be a keystroke ahead of `settings`.
   */
  readonly onChange: (change: (document: ToolkitSettings) => ToolkitSettings) => void;
  readonly modelPicker?: SettingsModelPicker | undefined;
  /** The settings the panel opened with: a field emptied and typed again keeps the key it had there. */
  readonly opened: ToolkitSettings;
}

const EMPTY: ToolkitSettings = {};

function TextField({
  label,
  value,
  disabled,
  testId,
  helper,
  onChange,
}: {
  readonly label: string;
  readonly value: string;
  readonly disabled: boolean;
  readonly testId: string;
  readonly helper?: string | undefined;
  readonly onChange: (value: string) => void;
}): React.JSX.Element {
  return (
    <InputBase
      label={label}
      value={value}
      disabled={disabled}
      helperText={helper}
      onChange={(event) => {
        onChange(event.target.value);
      }}
      slotProps={{ htmlInput: { 'data-testid': testId } }}
    />
  );
}

function PlannerField({ value, disabled, onChange }: { readonly value: PlannerSetting; readonly disabled: boolean; readonly onChange: (value: PlannerSetting) => void }) {
  return (
    <Stack sx={{ gap: 0.5 }}>
      <Typography variant="labelMedium">{t('deepwiki.generate.planner', 'Planner')}</Typography>
      <ToggleButtonGroup
        exclusive
        size="small"
        value={value}
        disabled={disabled}
        onChange={(_event, next: PlannerSetting | null) => {
          onChange(next ?? '');
        }}
        aria-label={t('deepwiki.generate.planner', 'Planner')}
        data-testid="wiki-settings-planner"
      >
        <ToggleButton value="">{t('deepwiki.settings.form.plannerDefault', 'Default')}</ToggleButton>
        <ToggleButton value="deepagents">{t('deepwiki.generate.plannerAgentic', 'Agentic')}</ToggleButton>
        <ToggleButton value="cluster">{t('deepwiki.generate.plannerCluster', 'Clustering')}</ToggleButton>
      </ToggleButtonGroup>
    </Stack>
  );
}

export function WikiSettingsForm({ settings, onChange, modelPicker, opened }: WikiSettingsFormProps): React.JSX.Element {
  const disabled = settings === null;
  const document = settings ?? EMPTY;
  const values = readCommonSettings(document);
  const keys = useMemo(() => fieldKeys(opened), [opened]);
  const set = (field: Parameters<typeof writeCommonSetting>[1]) => (value: string | boolean | null) => {
    onChange((live) => writeCommonSetting(live, field, value, keys[field]));
  };
  const on = {
    repository: set('repository'),
    branch: set('branch'),
    llmModel: set('llmModel'),
    embeddingModel: set('embeddingModel'),
    planner: set('planner'),
    skipTests: set('skipTests'),
  };
  return (
    <Stack sx={{ gap: 2 }} data-testid="wiki-settings-form">
      {disabled ? (
        <Typography variant="bodySmall" sx={{ color: 'role.warning' }} data-testid="wiki-settings-form-disabled">
          {t('deepwiki.settings.form.invalidJson', 'The JSON under Advanced JSON does not parse. Fix it there to use these fields again.')}
        </Typography>
      ) : null}
      <TextField
        label={t('deepwiki.settings.form.repository', 'Repository')}
        value={values.repository}
        disabled={disabled}
        testId="wiki-settings-repository"
        helper={t('deepwiki.settings.form.repositoryHelp', 'owner/repo. Leave empty to use the repository of the code toolkit.')}
        onChange={on.repository}
      />
      <TextField label={t('deepwiki.settings.form.branch', 'Branch')} value={values.branch} disabled={disabled} testId="wiki-settings-branch" onChange={on.branch} />
      <Stack sx={{ gap: 0.5 }}>
        <Typography variant="labelMedium">{t('deepwiki.settings.form.llmModel', 'Chat model')}</Typography>
        {modelPicker === undefined ? (
          <TextField label="" value={values.llmModel} disabled={disabled} testId="wiki-settings-llm-model" onChange={on.llmModel} />
        ) : (
          modelPicker({ value: values.llmModel, onChange: on.llmModel, disabled })
        )}
      </Stack>
      <TextField
        label={t('deepwiki.settings.form.embeddingModel', 'Embedding model')}
        value={values.embeddingModel ?? ''}
        disabled={disabled || values.embeddingModel === null}
        testId="wiki-settings-embedding-model"
        helper={values.embeddingModel === null ? t('deepwiki.settings.form.embeddingJson', 'Set as an object: edit it under Advanced JSON.') : undefined}
        onChange={on.embeddingModel}
      />
      <PlannerField value={values.planner} disabled={disabled} onChange={on.planner} />
      <FormControlLabel
        control={
          <BaseSwitch
            checked={values.skipTests ?? true}
            disabled={disabled}
            onChange={(_event, checked) => {
              on.skipTests(checked);
            }}
            data-testid="wiki-settings-skip-tests"
          />
        }
        label={t('deepwiki.generate.excludeTests', 'Skip tests')}
      />
    </Stack>
  );
}
