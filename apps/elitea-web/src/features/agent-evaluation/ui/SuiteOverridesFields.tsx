/**
 * What a suite changes for its own runs (issue 4140): the weight and target of
 * a dimension. Nothing here edits the dimension in the library; a run started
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

/** The name on its own line: a dimension name is long, and the column beside the chat is narrow. */
const overrideSx = { display: 'grid', gridTemplateColumns: 'repeat(3, minmax(0, 1fr))', gap: 1, pb: 1 } as const;

interface SuiteOverridesFieldsProps {
  readonly dimensions: readonly EvalDimension[];
  readonly overrides: OverridesForm;
  readonly disabled: boolean;
  readonly onOverrides: (next: OverridesForm) => void;
}

/** The built-in expected-path dimension has a fixed target; the rest are the person's to override. */
function overridable(dimension: EvalDimension): boolean {
  return !dimension.allowed_engines.includes(EVAL_ENGINE.path);
}

export function SuiteOverridesFields(props: SuiteOverridesFieldsProps): ReactNode {
  const { dimensions, overrides, disabled, onOverrides } = props;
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
          <Box key={dimension.id} sx={overrideSx} data-testid={`suite-override-${dimension.id}`}>
            <Typography variant="bodyMedium" sx={{ gridColumn: '1 / -1', overflowWrap: 'anywhere' }}>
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
    </Box>
  );
}
