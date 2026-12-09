import { memo } from 'react';

import { Box, Slider, Typography } from '@mui/material';

import { t } from '@/shared/i18n';

interface ReasoningSliderProps {
  value: string;
  onChange: (value: string) => void;
  disabled?: boolean;
}

const REASONING_LABEL_MEDIUM = t('widgets.llmModelSelector.reasoningSlider.labelMedium', 'Medium');

const REASONING_OPTIONS = [
  { value: 'auto', label: t('widgets.llmModelSelector.reasoningSlider.labelAuto', 'Auto'), mark: t('widgets.llmModelSelector.reasoningSlider.labelAuto', 'Auto') },
  { value: 'off', label: t('widgets.llmModelSelector.reasoningSlider.labelOff', 'Off'), mark: t('widgets.llmModelSelector.reasoningSlider.labelOff', 'Off') },
  { value: 'minimal', label: t('widgets.llmModelSelector.reasoningSlider.labelMinimal', 'Minimal') },
  { value: 'low', label: t('widgets.llmModelSelector.reasoningSlider.labelLow', 'Low'), mark: t('widgets.llmModelSelector.reasoningSlider.labelLow', 'Low') },
  { value: 'medium', label: REASONING_LABEL_MEDIUM, mark: REASONING_LABEL_MEDIUM },
  { value: 'high', label: t('widgets.llmModelSelector.reasoningSlider.labelHigh', 'High'), mark: t('widgets.llmModelSelector.reasoningSlider.labelHigh', 'High') },
  { value: 'xhigh', label: t('widgets.llmModelSelector.reasoningSlider.labelXHigh', 'Extra high') },
  { value: 'max', label: t('widgets.llmModelSelector.reasoningSlider.labelMax', 'Max'), mark: t('widgets.llmModelSelector.reasoningSlider.labelMax', 'Max') },
] as const;

const DEFAULT_INDEX = REASONING_OPTIONS.findIndex((opt) => opt.value === 'medium');

function normalizeEffort(value: string): string {
  return value === 'none' ? 'off' : value;
}

/** Reasoning effort slider (Auto / Off / Minimal / Low / Medium / High / Extra high / Max). */
export const ReasoningSlider = memo(({ value, onChange, disabled }: ReasoningSliderProps) => {
  const normalized = normalizeEffort(value);
  const foundIndex = REASONING_OPTIONS.findIndex((opt) => opt.value === normalized);
  const numericValue = foundIndex >= 0 ? foundIndex : DEFAULT_INDEX;
  const activeOption = REASONING_OPTIONS[numericValue];

  const handleChange = (_event: Event | React.SyntheticEvent, newValue: number | number[]) => {
    const num = (Array.isArray(newValue) ? newValue[0] : newValue) ?? DEFAULT_INDEX;
    onChange(REASONING_OPTIONS[num]?.value ?? 'medium');
  };

  const marks = REASONING_OPTIONS.map((opt, idx) => ({
    value: idx,
    ...('mark' in opt && opt.mark ? { label: opt.mark } : {}),
  }));

  return (
    <Box>
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', mb: 0.5 }}>
        <Typography variant="bodyMedium" component="p">{t('widgets.llmModelSelector.reasoningSlider.title', 'Reasoning effort')}</Typography>
        <Typography variant="bodyMedium" component="p">
          {activeOption?.label ?? REASONING_LABEL_MEDIUM}
        </Typography>
      </Box>
      <Slider
        value={numericValue}
        onChange={handleChange}
        disabled={disabled}
        min={0}
        max={REASONING_OPTIONS.length - 1}
        step={1}
        marks={marks}
        getAriaValueText={(idx) => REASONING_OPTIONS[idx]?.label ?? REASONING_LABEL_MEDIUM}
        aria-label={t('widgets.llmModelSelector.reasoningSlider.title', 'Reasoning effort')}
      />
    </Box>
  );
});

ReasoningSlider.displayName = 'ReasoningSlider';
