/**
 * The two things a suite changes for its own runs (issues 4140 and 4148): the
 * weight and target of a dimension, and the cases it leaves out. Nothing here
 * edits the dimension in the library or a case in its dataset; a run started
 * with the suite copies the values at start.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { EMPTY_OVERRIDE, type DimensionOverrideForm, type OverridesForm } from '../lib/suiteOverrides';
import { EVAL_ENGINE, EVAL_TARGET_OPERATORS, type EvalDimension } from '../model/types';

interface SuiteOverridesFieldsProps {
  readonly dimensions: readonly EvalDimension[];
  readonly overrides: OverridesForm;
  readonly excludedCases: string;
  readonly disabled: boolean;
  readonly onOverrides: (next: OverridesForm) => void;
  readonly onExcluded: (next: string) => void;
}

/** The built-in expected-path dimension has a fixed target; the rest are the person's to override. */
function overridable(dimension: EvalDimension): boolean {
  return !dimension.allowed_engines.includes(EVAL_ENGINE.path);
}

export function SuiteOverridesFields(props: SuiteOverridesFieldsProps): ReactNode {
  const { dimensions, overrides, excludedCases, disabled, onOverrides, onExcluded } = props;
  const patch = (id: string, change: Partial<DimensionOverrideForm>): void =>
    onOverrides({ ...overrides, [id]: { ...(overrides[id] ?? EMPTY_OVERRIDE), ...change } });

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="suite-overrides">
      <Typography variant="bodySmall" color="role.text">
        {t(
          'features.agentEvaluation.suites.overridesExplainer',
          'For runs of these limits only: a weight and a target that replace the library values, and cases left out of the run. The library and the dataset keep their own. A finished run keeps what it ran with.',
        )}
      </Typography>
      {dimensions.filter(overridable).map((dimension) => {
        const override = overrides[dimension.id] ?? EMPTY_OVERRIDE;
        return (
          <Box key={dimension.id} sx={{ display: 'flex', gap: 1, alignItems: 'center' }} data-testid={`suite-override-${dimension.id}`}>
            <Typography variant="bodyMedium" sx={{ flex: 1, minWidth: 0 }}>
              {dimension.name}
            </Typography>
            <TextField
              size="small"
              label={t('features.agentEvaluation.suites.weightLabel', 'Weight')}
              value={override.weight}
              disabled={disabled}
              placeholder={String(dimension.default_weight)}
              slotProps={{ htmlInput: { 'data-testid': `suite-override-weight-${dimension.id}`, inputMode: 'decimal' } }}
              onChange={(event) => patch(dimension.id, { weight: event.target.value })}
            />
            <TextField
              select
              size="small"
              label={t('features.agentEvaluation.suites.operatorLabel', 'Target is')}
              value={override.operator}
              disabled={disabled}
              slotProps={{ htmlInput: { 'data-testid': `suite-override-operator-${dimension.id}` } }}
              sx={{ minWidth: 96 }}
              onChange={(event) => patch(dimension.id, { operator: event.target.value })}
            >
              <MenuItem value="">{t('features.agentEvaluation.suites.libraryTarget', 'Library')}</MenuItem>
              {EVAL_TARGET_OPERATORS.map((operator) => (
                <MenuItem key={operator} value={operator}>
                  {operator}
                </MenuItem>
              ))}
            </TextField>
            <TextField
              size="small"
              label={t('features.agentEvaluation.suites.targetLabel', 'Target')}
              value={override.target}
              disabled={disabled}
              placeholder={dimension.default_target === null || dimension.default_target === undefined ? '' : String(dimension.default_target)}
              slotProps={{ htmlInput: { 'data-testid': `suite-override-target-${dimension.id}`, inputMode: 'decimal' } }}
              onChange={(event) => patch(dimension.id, { target: event.target.value })}
            />
          </Box>
        );
      })}
      <TextField
        size="small"
        label={t('features.agentEvaluation.suites.excludedLabel', 'Cases left out (case numbers)')}
        value={excludedCases}
        disabled={disabled}
        helperText={t(
          'features.agentEvaluation.suites.excludedHelp',
          'For example 12, 14. A case left out here stays in its dataset and in every other run.',
        )}
        slotProps={{ htmlInput: { 'data-testid': 'suite-excluded-cases' } }}
        onChange={(event) => onExcluded(event.target.value)}
      />
    </Box>
  );
}
