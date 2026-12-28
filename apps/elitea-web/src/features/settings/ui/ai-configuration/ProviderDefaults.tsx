/**
 * The defaults of the project, on top of the page: for each purpose the model
 * that is used when nothing else is chosen. A purpose with no model yet says
 * so and offers the add action; a default that is not set says that, too.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import MuiLink from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { InfoLabelWithTooltip } from '@/shared/ui/InfoLabelWithTooltip';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import { defaultValueOf, tierDefaultValueOf } from '../../lib/ai-configuration/providerGating';
import type { Purpose } from '../../lib/ai-configuration/providerModel';
import type { ModelOptionsResult } from '../../lib/ai-configuration/useModelOptions';
import { cardRadiusSx } from './providerStyles';

interface DefaultSpec {
  readonly saveKey: string;
  readonly purpose: Purpose;
  readonly label: string;
  readonly hint: string;
  readonly value: string;
  readonly options: { value: string; label: string }[];
}

/** One entry per default, in the order the page shows them. */
function defaultSpecs(models: ModelOptionsResult): DefaultSpec[] {
  const { llm, embedding, image_generation: image, asr, tts } = models.sectionData;
  return [
    {
      saveKey: 'llm',
      purpose: 'llm',
      label: t('ai-providers.defaults.chat', 'Chat'),
      hint: t('ai-providers.defaults.chatHint', 'Used for most AI activity. The system may switch to the low-tier or high-tier model when needed.'),
      value: defaultValueOf(llm),
      options: models.modelOptions,
    },
    {
      saveKey: 'llm_high_tier',
      purpose: 'llm',
      label: t('ai-providers.defaults.high', 'Chat, high-tier'),
      hint: t('ai-providers.defaults.highHint', 'Used for complex tasks that need stronger reasoning or better answers.'),
      value: tierDefaultValueOf(llm.high_tier_default_model_name, llm.high_tier_default_model_project_id),
      options: models.highTierModelOptions,
    },
    {
      saveKey: 'llm_low_tier',
      purpose: 'llm',
      label: t('ai-providers.defaults.low', 'Chat, low-tier'),
      hint: t('ai-providers.defaults.lowHint', 'Used for simple tasks where a fast, cheap answer is better.'),
      value: tierDefaultValueOf(llm.low_tier_default_model_name, llm.low_tier_default_model_project_id),
      options: models.lowTierModelOptions,
    },
    {
      saveKey: 'embedding',
      purpose: 'embedding',
      label: t('ai-providers.defaults.embedding', 'Embeddings'),
      hint: t('ai-providers.defaults.embeddingHint', 'Turns content into vectors for indexing, search and retrieval.'),
      value: defaultValueOf(embedding),
      options: models.embeddingModelOptions,
    },
    {
      saveKey: 'image_generation',
      purpose: 'image_generation',
      label: t('ai-providers.defaults.image', 'Image generation'),
      hint: t('ai-providers.defaults.imageHint', 'Used when someone asks for an image.'),
      value: defaultValueOf(image),
      options: models.imageGenerationOptions,
    },
    {
      saveKey: 'asr',
      purpose: 'asr',
      label: t('ai-providers.defaults.asr', 'Speech recognition'),
      hint: t('ai-providers.defaults.asrHint', 'Turns audio into text.'),
      value: defaultValueOf(asr),
      options: models.asrOptions,
    },
    {
      saveKey: 'tts',
      purpose: 'tts',
      label: t('ai-providers.defaults.tts', 'Text to speech'),
      hint: t('ai-providers.defaults.ttsHint', 'Reads text aloud.'),
      value: defaultValueOf(tts),
      options: models.ttsOptions,
    },
  ];
}

export interface ProviderDefaultsProps {
  readonly models: ModelOptionsResult;
  readonly canEdit: boolean;
  readonly errors: Readonly<Record<string, string>>;
  readonly onChange: (saveKey: string) => (value: string) => void;
  /** Opens the add dialog on its model part; absent when the caller may not add. */
  readonly onAddModel?: (() => void) | undefined;
}

function helperOf(spec: DefaultSpec, canEdit: boolean): string | undefined {
  if (spec.options.length === 0) return t('ai-providers.defaults.noModels', 'No model of this kind yet. Add one to choose a default.');
  if (!canEdit) return undefined;
  if (spec.options.some((option) => option.value === spec.value)) return undefined;
  return t('ai-providers.defaults.notSet', 'No default chosen.');
}

/** A kind with no model and no default has nothing to choose: it is named in one line instead of drawn as an empty field. */
const isSetUp = (spec: DefaultSpec): boolean => spec.options.length > 0 || spec.value.split('<<>>')[0] !== '';

export function ProviderDefaults({ models, canEdit, errors, onChange, onAddModel }: ProviderDefaultsProps): ReactNode {
  const specs = defaultSpecs(models);
  const missing = specs.filter((spec) => !isSetUp(spec));
  return (
    <Box
      component="section"
      aria-labelledby="ai-providers-defaults-title"
      data-testid="ai-providers-defaults"
      sx={[{ border: 1, borderColor: 'role.border', padding: 2, display: 'flex', flexDirection: 'column', gap: 2 }, cardRadiusSx]}
    >
      <Box>
        <Typography variant="headingSmall" component="h2" id="ai-providers-defaults-title" sx={{ color: 'role.text' }}>
          {t('ai-providers.defaults.title', 'Defaults')}
        </Typography>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {canEdit
            ? t('ai-providers.defaults.subtitle', 'The model each kind of work uses when nothing else is chosen.')
            : t('ai-providers.defaults.readOnly', 'The model each kind of work uses. Only project admins can change them.')}
        </Typography>
      </Box>
      <Box sx={{ display: 'grid', gap: 2, gridTemplateColumns: 'repeat(auto-fill, minmax(15rem, 1fr))' }}>
        {specs.filter(isSetUp).map((spec) => {
          const helper = helperOf(spec, canEdit);
          return (
            <Box key={spec.saveKey} data-testid={`default-${spec.saveKey}`} sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0 }}>
              <InfoLabelWithTooltip label={spec.label} tooltip={spec.hint} variant="labelMedium" iconSize={12} />
              <SingleSelect
                value={spec.value}
                onChange={onChange(spec.saveKey)}
                options={spec.options}
                disabled={!canEdit || spec.options.length === 0}
                placeholder={t('ai-providers.defaults.placeholder', 'Not set')}
                error={errors[spec.saveKey] ?? ''}
              />
              {helper === undefined ? null : (
                <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
                  {helper}
                </Typography>
              )}
            </Box>
          );
        })}
      </Box>
      {missing.length === 0 ? null : (
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1.5, flexWrap: 'wrap' }} data-testid="defaults-missing">
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
            {t('ai-providers.defaults.missing', 'Not set up yet: {{kinds}}', { kinds: missing.map((spec) => spec.label).join(' · ') })}
          </Typography>
          {onAddModel === undefined ? null : (
            <MuiLink component="button" type="button" variant="bodySmall" onClick={onAddModel} data-testid="defaults-add-model" sx={{ color: 'role.primaryText' }}>
              {t('ai-providers.action.addModel', 'Add a model')}
            </MuiLink>
          )}
        </Box>
      )}
    </Box>
  );
}
