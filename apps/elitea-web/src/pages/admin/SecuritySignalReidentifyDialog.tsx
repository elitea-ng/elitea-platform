/**
 * The confirmation of a re-identification (ADR-0058 E7.3, issue 2431): a
 * reason code from a fixed list, never free text, and for `legal_hold` the
 * hold it names. The confirm stays off until a reason (and, for a legal
 * hold, a hold) is chosen, so a request without one is never sent.
 *
 * A caller who manages legal holds picks an active `user` hold from the
 * list; anyone else types the hold's number, which the server checks (an
 * active `user` hold that names the person, or 403).
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { ADMIN_ACTION } from './adminItemIds';
import { useAdminConsole } from './api/adminConsoleApi';
import { useLegalHolds } from './api/adminRetentionApi';
import { REIDENTIFY_REASONS, type AccessReasonCode } from './api/securitySignalTriageApi';
import { accessReasonLabel } from './securitySignalTriageCopy';

export interface ReidentifyChoice {
  readonly reasonCode: AccessReasonCode;
  readonly holdId: number | undefined;
}

export interface SecuritySignalReidentifyDialogProps {
  readonly open: boolean;
  /** Who is resolved, in words: the actor, the person the signal is about, the author. */
  readonly subject: string;
  readonly busy: boolean;
  readonly error: string | undefined;
  readonly onClose: () => void;
  readonly onConfirm: (choice: ReidentifyChoice) => void;
}

const TEST_ID = 'security-signal-reidentify-dialog';

/** A hold number as typed: a positive safe integer, or undefined (never a rounded one). */
function holdNumber(text: string): number | undefined {
  if (!/^[1-9]\d{0,15}$/.test(text)) return undefined;
  const value = Number(text);
  return Number.isSafeInteger(value) ? value : undefined;
}

function HoldField({ value, onChange }: { readonly value: string; readonly onChange: (value: string) => void }): ReactNode {
  const listsHolds = useAdminConsole().holdsAction(ADMIN_ACTION.legalHoldManage) === true;
  const holds = useLegalHolds(true, listsHolds);
  const userHolds = listsHolds ? (holds.data ?? []).filter((hold) => hold.scope === 'user') : [];
  const label = t('pages.admin.securitySignals.reidentify.hold', 'Legal hold');
  if (userHolds.length === 0) {
    return (
      <TextField fullWidth required size="small" label={label} value={value} onChange={(event) => onChange(event.target.value.trim())}
        helperText={t('pages.admin.securitySignals.reidentify.holdHelp', 'The number of an active legal hold on this person.')}
        slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': `${TEST_ID}-hold` } }}
      />
    );
  }
  return (
    <TextField select fullWidth required size="small" label={label} value={value} onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { 'data-testid': `${TEST_ID}-hold` } }}
    >
      {userHolds.map((hold) => (
        <MenuItem key={hold.id} value={String(hold.id)}>
          {t('pages.admin.securitySignals.reidentify.holdOption', 'Hold {{id}}', { id: hold.id })}
        </MenuItem>
      ))}
    </TextField>
  );
}

export function SecuritySignalReidentifyDialog(props: SecuritySignalReidentifyDialogProps): ReactNode {
  const { open, subject, busy, error, onClose, onConfirm } = props;
  const [code, setCode] = useState<AccessReasonCode | ''>('');
  const [hold, setHold] = useState('');
  // Each opening starts empty: a reason or a hold is never carried over.
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      setCode('');
      setHold('');
    }
  }
  const legalHold = code === 'legal_hold';
  const holdId = legalHold ? holdNumber(hold) : undefined;
  const reason = code === '' ? undefined : code;
  const ready = reason !== undefined && (!legalHold || holdId !== undefined);
  return (
    <BaseModal
      open={open}
      data-testid={TEST_ID}
      title={t('pages.admin.securitySignals.reidentify.title', 'Resolve {{subject}}?', { subject })}
      onClose={onClose}
      onConfirm={() => {
        if (ready) onConfirm({ reasonCode: reason, holdId });
      }}
      content={
        <Stack spacing={2}>
          <Typography variant="bodyMedium">
            {t('pages.admin.securitySignals.reidentify.body', 'The person behind the pseudonym is shown here only. The resolution and your reason are recorded in the security audit trail.')}
          </Typography>
          <TextField select fullWidth required size="small" value={code}
            label={t('pages.admin.securitySignals.reason.label', 'Reason')}
            onChange={(event) => setCode(event.target.value as AccessReasonCode)}
            helperText={code === '' ? t('pages.admin.securitySignals.reason.required', 'Choose a reason to continue.') : undefined}
            slotProps={{ htmlInput: { 'data-testid': `${TEST_ID}-reason` } }}
          >
            {REIDENTIFY_REASONS.map((entry) => (
              <MenuItem key={entry} value={entry}>{accessReasonLabel(entry)}</MenuItem>
            ))}
          </TextField>
          {legalHold ? <HoldField value={hold} onChange={setHold} /> : null}
          {error === undefined ? null : <Alert severity="error" data-testid={`${TEST_ID}-error`}>{error}</Alert>}
        </Stack>
      }
      actions={{
        confirmText: t('pages.admin.securitySignals.reidentify.confirm', 'Resolve'),
        confirming: busy,
        confirmDisabled: !ready,
      }}
    />
  );
}
