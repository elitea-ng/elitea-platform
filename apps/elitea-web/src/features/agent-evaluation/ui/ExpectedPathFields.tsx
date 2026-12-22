/** The three fields of a case's expected tool path (issue 4135). */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { pathFormError, type ExpectedPathForm } from '../lib/expectedPath';

const fieldsSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1 };

interface ExpectedPathFieldsProps {
  readonly form: ExpectedPathForm;
  readonly disabled?: boolean;
  readonly onChange: (form: ExpectedPathForm) => void;
}

export function ExpectedPathFields({ form, disabled = false, onChange }: ExpectedPathFieldsProps): ReactNode {
  const error = pathFormError(form);
  return (
    <Box sx={fieldsSx} data-testid="case-expected-path">
      <Typography variant="labelMedium" component="h3">
        {t('features.agentEvaluation.path.title', 'Expected tool path (optional)')}
      </Typography>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'features.agentEvaluation.path.help',
          'Judged by the platform on every step of an agent run (the runtime_plane mode), never by a model. A broken rule fails the case on the Expected path dimension and is named in the result.',
        )}
      </Typography>
      <TextField
        fullWidth
        multiline
        disabled={disabled}
        label={t('features.agentEvaluation.path.requiredLabel', 'Required calls, one per line (tool, then optional arguments as JSON)')}
        value={form.required}
        slotProps={{ htmlInput: { 'data-testid': 'case-path-required' } }}
        onChange={(event) => onChange({ ...form, required: event.target.value })}
      />
      <TextField
        fullWidth
        disabled={disabled}
        label={t('features.agentEvaluation.path.forbiddenLabel', 'Forbidden tools, separated by commas')}
        value={form.forbidden}
        slotProps={{ htmlInput: { 'data-testid': 'case-path-forbidden' } }}
        onChange={(event) => onChange({ ...form, forbidden: event.target.value })}
      />
      <TextField
        fullWidth
        disabled={disabled}
        label={t('features.agentEvaluation.path.maxLabel', 'Most tool calls')}
        value={form.maxCalls}
        slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': 'case-path-max' } }}
        onChange={(event) => onChange({ ...form, maxCalls: event.target.value })}
      />
      {error !== undefined && (
        <Typography role="alert" variant="bodySmall" color="error" data-testid="case-path-error">
          {error}
        </Typography>
      )}
    </Box>
  );
}
