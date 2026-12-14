/**
 * Throttle user in a security signal's drawer (ADR-0058 decision 5, E5.14c,
 * issue 2677): caps the LLM requests of the person the signal names as its
 * subject, for a chosen time (at most one day, the platform's maximum),
 * with a reason. The throttle ends by itself and shows on the Responses tab,
 * where it can be ended early.
 *
 * Disabled, with the reason shown, for a signal that names its person as
 * affected or names no person, and for a caller without the review action
 * or llm.policy.manage (`throttleGate`). The server refuses the same.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { adminWritableWhen } from './adminWriteAccess';
import type { SecuritySignalDetail } from './api/securitySignalListApi';
import { useThrottleUser } from './api/securitySignalResponsesApi';
import { REVIEW_REASONS, type ReviewReason } from './api/securitySignalTriageApi';
import { durationText, RESPONSE_DURATIONS } from './securityResponsesCopy';
import { throttleGate, useSignalActions } from './securitySignalAccess';
import { reviewReasonLabel } from './securitySignalTriageCopy';

const RATES = [1, 2, 5, 10, 20, 60] as const;

interface DialogProps {
  readonly signalId: string;
  readonly writable: boolean;
  readonly onClose: () => void;
  readonly onDone: () => void;
}

function ThrottleDialog({ signalId, writable, onClose, onDone }: DialogProps): ReactNode {
  const throttle = adminWritableWhen('security-signals', writable).guard(useThrottleUser(signalId));
  const [reason, setReason] = useState<ReviewReason | ''>('');
  const [duration, setDuration] = useState<number>(3600);
  const [rate, setRate] = useState<number>(5);
  const select = (testId: string) => ({ htmlInput: { 'data-testid': `security-signal-throttle-${testId}` } });
  return (
    <BaseModal open data-testid="security-signal-throttle-dialog" onClose={onClose}
      title={t('pages.admin.securitySignals.respond.throttleTitle', 'Throttle the person?')}
      onConfirm={() => {
        if (reason !== '') throttle.mutate({ reasonCode: reason, durationSeconds: duration, requestsPerMin: rate }, { onSuccess: onDone });
      }}
      actions={{ confirmText: t('pages.admin.securitySignals.respond.throttle', 'Throttle user'), confirming: throttle.isPending, confirmDisabled: reason === '' }}
      content={
        <Stack spacing={2}>
          <Typography variant="bodyMedium">
            {t('pages.admin.securitySignals.respond.throttleBody', 'The person the signal names gets a ceiling on LLM requests. It ends by itself; the Responses tab lists it and can end it early.')}
          </Typography>
          <TextField select required size="small" label={t('pages.admin.securitySignals.reason.label', 'Reason')} value={reason}
            onChange={(event) => setReason(event.target.value as ReviewReason)} slotProps={select('reason')}>
            {REVIEW_REASONS.map((entry) => <MenuItem key={entry} value={entry}>{reviewReasonLabel(entry)}</MenuItem>)}
          </TextField>
          <TextField select size="small" label={t('pages.admin.securityResponses.duration', 'For')} value={duration}
            onChange={(event) => setDuration(Number(event.target.value))} slotProps={select('duration')}>
            {RESPONSE_DURATIONS.map((entry) => <MenuItem key={entry} value={entry}>{durationText(entry)}</MenuItem>)}
          </TextField>
          <TextField select size="small" label={t('pages.admin.securityResponses.rate', 'Requests a minute')} value={rate}
            onChange={(event) => setRate(Number(event.target.value))} slotProps={select('rate')}>
            {RATES.map((entry) => <MenuItem key={entry} value={entry}>{entry}</MenuItem>)}
          </TextField>
          {throttle.isError ? (
            <Alert severity="error" data-testid="security-signal-throttle-error">
              {serverErrorMessage(throttle.error, t('pages.admin.securitySignals.respond.throttleError', 'The person could not be throttled.'))}
            </Alert>
          ) : null}
        </Stack>
      }
    />
  );
}

export function SecuritySignalThrottle({ detail }: { readonly detail: SecuritySignalDetail }): ReactNode {
  const gate = throttleGate(useSignalActions(), detail.actor);
  const [open, setOpen] = useState(false);
  const [done, setDone] = useState(false);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      <Box>
        <Button size="small" variant="secondary" disabled={gate.disabled} title={gate.reason}
          data-testid="security-signal-action-throttle_user" data-disabled-reason={gate.reason}
          onClick={() => { setDone(false); setOpen(true); }}>
          {t('pages.admin.securitySignals.respond.throttle', 'Throttle user')}
        </Button>
      </Box>
      {gate.reason === undefined ? null : (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-signal-action-throttle_user-reason">
          {t('pages.admin.securitySignals.respond.throttle', 'Throttle user')}: {gate.reason}
        </Typography>
      )}
      {done ? (
        <Alert severity="success" data-testid="security-signal-throttle-done">
          {t('pages.admin.securitySignals.respond.throttleDone', 'Throttled. The Responses tab lists it and can end it early.')}
        </Alert>
      ) : null}
      {open ? (
        <ThrottleDialog signalId={detail.signal_id} writable={!gate.disabled} onClose={() => setOpen(false)}
          onDone={() => { setOpen(false); setDone(true); }} />
      ) : null}
    </Box>
  );
}
