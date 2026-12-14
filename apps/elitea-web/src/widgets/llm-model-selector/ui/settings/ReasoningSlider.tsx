import { memo } from 'react';

import { Box, Slider, type Theme, Typography } from '@mui/material';

import { t } from '@/shared/i18n';

import type { ReasoningControl } from '../../lib/types';

interface ReasoningSliderProps {
  value: string;
  onChange: (value: string) => void;
  disabled?: boolean;
  reasoningControl?: ReasoningControl | undefined;
}

interface SliderOption {
  value: string;
  label: string;
  mark?: string;
}

const REASONING_LABEL_AUTO = t('widgets.llmModelSelector.reasoningSlider.labelAuto', 'Auto');
const REASONING_LABEL_OFF = t('widgets.llmModelSelector.reasoningSlider.labelOff', 'Off');
const REASONING_LABEL_ON = t('widgets.llmModelSelector.reasoningSlider.labelOn', 'On');
const REASONING_LABEL_MEDIUM = t('widgets.llmModelSelector.reasoningSlider.labelMedium', 'Medium');
const REASONING_LABEL_ALWAYS_ON = t('widgets.llmModelSelector.reasoningSlider.labelAlwaysOn', 'Always on');

const EFFORT_OPTIONS: readonly SliderOption[] = [
  { value: 'auto', label: REASONING_LABEL_AUTO, mark: REASONING_LABEL_AUTO },
  { value: 'off', label: REASONING_LABEL_OFF, mark: REASONING_LABEL_OFF },
  { value: 'low', label: t('widgets.llmModelSelector.reasoningSlider.labelLow', 'Low'), mark: t('widgets.llmModelSelector.reasoningSlider.labelLow', 'Low') },
  { value: 'medium', label: REASONING_LABEL_MEDIUM, mark: REASONING_LABEL_MEDIUM },
  { value: 'high', label: t('widgets.llmModelSelector.reasoningSlider.labelHigh', 'High'), mark: t('widgets.llmModelSelector.reasoningSlider.labelHigh', 'High') },
  { value: 'xhigh', label: t('widgets.llmModelSelector.reasoningSlider.labelXHigh', 'Extra high') },
  { value: 'max', label: t('widgets.llmModelSelector.reasoningSlider.labelMax', 'Max'), mark: t('widgets.llmModelSelector.reasoningSlider.labelMax', 'Max') },
];

const TOGGLE_OPTIONS: readonly SliderOption[] = [
  { value: 'auto', label: REASONING_LABEL_AUTO, mark: REASONING_LABEL_AUTO },
  { value: 'off', label: REASONING_LABEL_OFF, mark: REASONING_LABEL_OFF },
  { value: 'medium', label: REASONING_LABEL_ON, mark: REASONING_LABEL_ON },
];

function normalizeEffort(value: string): string {
  return value === 'none' ? 'off' : value;
}

function optionsForControl(reasoningControl: ReasoningControl | undefined): readonly SliderOption[] {
  return reasoningControl === 'toggle' ? TOGGLE_OPTIONS : EFFORT_OPTIONS;
}

function resolveOptionIndex(options: readonly SliderOption[], normalized: string, isToggle: boolean): number {
  const exact = options.findIndex((opt) => opt.value === normalized);
  if (exact >= 0) return exact;
  if (isToggle && normalized !== 'auto' && normalized !== 'off') {
    // Any explicit effort level maps to the On stop on a toggle model.
    return options.length - 1;
  }
  const mediumIdx = options.findIndex((opt) => opt.value === 'medium');
  return mediumIdx >= 0 ? mediumIdx : 0;
}

/** Reasoning effort slider, adapted to the model's `reasoning_control` form. */
export const ReasoningSlider = memo(({ value, onChange, disabled, reasoningControl }: ReasoningSliderProps) => {
  const title = t('widgets.llmModelSelector.reasoningSlider.title', 'Reasoning effort');

  if (reasoningControl === 'fixed_on') {
    return (
      <Box>
        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', mb: 0.5 }}>
          <Typography variant="bodyMedium" component="p">{title}</Typography>
          <Typography variant="bodyMedium" component="p">{REASONING_LABEL_ALWAYS_ON}</Typography>
        </Box>
        <Typography variant="bodySmall" component="p" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
          {t('widgets.llmModelSelector.reasoningSlider.fixedOnNote', 'This model always thinks and cannot be switched off.')}
        </Typography>
      </Box>
    );
  }

  const isToggle = reasoningControl === 'toggle';
  const options = optionsForControl(reasoningControl);
  const numericValue = resolveOptionIndex(options, normalizeEffort(value), isToggle);
  const activeOption = options[numericValue];

  const handleChange = (_event: Event | React.SyntheticEvent, newValue: number | number[]) => {
    const rawIdx = Array.isArray(newValue) ? newValue[0] : newValue;
    const picked = rawIdx !== undefined ? options[rawIdx] : undefined;
    onChange(picked?.value ?? 'medium');
  };

  const marks = options.map((opt, idx) => ({
    value: idx,
    ...(opt.mark ? { label: opt.mark } : {}),
  }));

  return (
    <Box>
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', mb: 0.5 }}>
        <Typography variant="bodyMedium" component="p">{title}</Typography>
        <Typography variant="bodyMedium" component="p">
          {activeOption?.label ?? REASONING_LABEL_MEDIUM}
        </Typography>
      </Box>
      <Slider
        value={numericValue}
        onChange={handleChange}
        disabled={disabled}
        min={0}
        max={options.length - 1}
        step={1}
        marks={marks}
        getAriaValueText={(idx) => options[idx]?.label ?? REASONING_LABEL_MEDIUM}
        aria-label={title}
      />
    </Box>
  );
});

ReasoningSlider.displayName = 'ReasoningSlider';
