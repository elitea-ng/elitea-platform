/**
 * The confirmation of one drawer action that states a reason code (E5.4b
 * issue 2669, E5.5b issue 2670): a central evidence read, Suspend agent,
 * Open user and Mark as false positive. The reason is a code from a fixed
 * list, never free text; the confirm stays off until one is chosen, so an
 * empty reason is never sent. The code goes in the request body.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

export interface SecuritySignalReasonDialogProps {
  readonly open: boolean;
  readonly title: string;
  /** What the confirm does, in one or two sentences. */
  readonly body: string;
  readonly codes: readonly string[];
  readonly label: (code: string) => string;
  readonly confirmText: string;
  /** Renders the confirm in the destructive colour. */
  readonly alarm?: boolean | undefined;
  readonly busy: boolean;
  /** The server's refusal, as a message; never retried by itself. */
  readonly error: string | undefined;
  readonly onClose: () => void;
  readonly onConfirm: (code: string) => void;
  readonly testId: string;
}

export function SecuritySignalReasonDialog(props: SecuritySignalReasonDialogProps): ReactNode {
  const { open, title, body, codes, label, confirmText, alarm, busy, error, onClose, onConfirm, testId } = props;
  const [code, setCode] = useState('');
  // Each opening starts with no reason: a reason chosen for one action or
  // read is never carried to the next, however the dialog was closed.
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) setCode('');
  }
  const close = (): void => {
    setCode('');
    onClose();
  };
  return (
    <BaseModal
      open={open}
      data-testid={testId}
      title={title}
      onClose={close}
      onConfirm={() => {
        if (code !== '') onConfirm(code);
      }}
      content={
        <Stack spacing={2}>
          <Typography variant="bodyMedium">{body}</Typography>
          <TextField
            select
            fullWidth
            required
            size="small"
            label={t('pages.admin.securitySignals.reason.label', 'Reason')}
            value={code}
            onChange={(event) => setCode(event.target.value)}
            helperText={code === '' ? t('pages.admin.securitySignals.reason.required', 'Choose a reason to continue.') : undefined}
            slotProps={{ htmlInput: { 'data-testid': `${testId}-reason` } }}
          >
            {codes.map((entry) => (
              <MenuItem key={entry} value={entry}>
                {label(entry)}
              </MenuItem>
            ))}
          </TextField>
          {error === undefined ? null : (
            <Alert severity="error" data-testid={`${testId}-error`}>
              {error}
            </Alert>
          )}
        </Stack>
      }
      actions={{ confirmText, alarm: alarm === true, confirming: busy, confirmDisabled: code === '' }}
    />
  );
}
