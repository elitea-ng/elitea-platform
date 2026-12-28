/**
 * The break-glass request form (ADR-0059 decision 5, "Path 1" step 1;
 * R3.10a, issue 2541): a reason code, a text, an optional ticket and a
 * duration.
 *
 * The duration's default and cap are the `break_glass` section's, which the
 * own-request route carries (`default_duration_minutes`,
 * `max_duration_minutes`): a requester need not hold the section. The form
 * holds the duration to the cap before it sends anything; the server holds
 * it again (`elevation_duration_over_cap`). There is no extension, and the
 * form says so: more time is a new request.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';

import {
  elevationRequestCreateReasonMax,
  elevationRequestCreateTicketMax,
} from '@/shared/api/generated/model/elevationRequestCreate.zod';
import { t } from '@/shared/i18n';

import { useAdminWritable, useAdminWriteControl } from './adminWriteAccess';
import { ADMIN_ITEM } from './adminItemIds';
import { elevationFailureReason, useCreateElevationRequest } from './api/adminBreakGlassApi';
import { ELEVATION_REASON_CODES, elevationReasonLabel } from './breakGlassCopy';

export interface BreakGlassRequestFormProps {
  readonly defaultMinutes: number;
  readonly maxMinutes: number;
}

/** Why the duration cannot be sent, or `undefined` when it can. */
function durationProblem(value: string, maxMinutes: number): string | undefined {
  // Digits only: `Number` also reads `1e1` and `0x10`, which the person did not mean.
  const minutes = /^\d+$/.test(value.trim()) ? Number(value.trim()) : Number.NaN;
  if (!Number.isInteger(minutes) || minutes < 1) {
    return t('pages.admin.breakGlass.form.durationWhole', 'Enter a whole number of minutes, at least 1.');
  }
  if (minutes > maxMinutes) {
    return t('pages.admin.breakGlass.form.durationOverCap', 'At most {{max}} minutes on this deployment.', {
      max: maxMinutes,
    });
  }
  return undefined;
}

export function BreakGlassRequestForm({ defaultMinutes, maxMinutes }: BreakGlassRequestFormProps): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.breakGlass);
  const control = useAdminWriteControl();
  const create = access.guard(useCreateElevationRequest());
  const [reasonCode, setReasonCode] = useState<string>(ELEVATION_REASON_CODES[0]);
  const [reason, setReason] = useState('');
  const [ticket, setTicket] = useState('');
  // A default above the cap (a section saved that way) starts at the cap.
  const [duration, setDuration] = useState(String(Math.min(defaultMinutes, maxMinutes)));
  const durationError = durationProblem(duration, maxMinutes);
  const ready = reason.trim() !== '' && durationError === undefined && !control.disabled && !create.isPending;

  const submit = (event: { preventDefault: () => void }): void => {
    event.preventDefault();
    if (!ready) return;
    const trimmedTicket = ticket.trim();
    create.mutate({
      reason_code: reasonCode,
      reason: reason.trim(),
      ...(trimmedTicket === '' ? {} : { ticket: trimmedTicket }),
      duration_minutes: Number(duration),
    });
  };

  return (
    <Box component="form" noValidate onSubmit={submit} data-testid="break-glass-request-form">
      <Stack spacing={2} sx={{ maxWidth: '40rem' }}>
        <TextField
          select
          size="small"
          label={t('pages.admin.breakGlass.form.reasonCode', 'Reason code')}
          value={reasonCode}
          onChange={(event) => setReasonCode(event.target.value)}
          data-testid="break-glass-reason-code"
        >
          {ELEVATION_REASON_CODES.map((code) => (
            <MenuItem key={code} value={code}>
              {elevationReasonLabel(code)}
            </MenuItem>
          ))}
        </TextField>
        <TextField
          required
          multiline
          minRows={3}
          size="small"
          label={t('pages.admin.breakGlass.form.reason', 'Why do you need it?')}
          value={reason}
          onChange={(event) => setReason(event.target.value.slice(0, elevationRequestCreateReasonMax))}
          slotProps={{ htmlInput: { 'data-testid': 'break-glass-reason' } }}
        />
        <TextField
          size="small"
          label={t('pages.admin.breakGlass.form.ticket', 'Ticket (optional)')}
          value={ticket}
          onChange={(event) => setTicket(event.target.value.slice(0, elevationRequestCreateTicketMax))}
          slotProps={{ htmlInput: { 'data-testid': 'break-glass-ticket' } }}
        />
        <TextField
          size="small"
          type="number"
          label={t('pages.admin.breakGlass.form.duration', 'Duration (minutes)')}
          value={duration}
          onChange={(event) => setDuration(event.target.value)}
          error={durationError !== undefined}
          helperText={
            durationError ??
            t(
              'pages.admin.breakGlass.form.durationHelp',
              'At most {{max}} minutes. There is no extension: more time is a new request after this one ends.',
              { max: maxMinutes },
            )
          }
          slotProps={{ htmlInput: { min: 1, max: maxMinutes, step: 1, 'data-testid': 'break-glass-duration' } }}
        />
        {create.isError ? (
          <Alert severity="error" data-testid="break-glass-request-error">
            {elevationFailureReason(create.error)}
          </Alert>
        ) : null}
        <Box>
          <Button
            type="submit"
            variant="elitea"
            color="primary"
            disabled={!ready}
            title={control.reason}
            data-testid="break-glass-request-submit"
          >
            {t('pages.admin.breakGlass.form.submit', 'Request elevation')}
          </Button>
        </Box>
      </Stack>
    </Box>
  );
}
