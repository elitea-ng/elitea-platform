/**
 * The first step of a mode change (ADR-0039 Amendment 2, issue 4133): the
 * target mode, the change note, the preflight and, for a rise to Enforce, what
 * would be refused. The person sees all of it BEFORE they go on to the reason
 * step. The server decides: it refuses a blocked rise, a missing
 * acknowledgement and a locked deployment whatever this dialog allows.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { GOVERNANCE_MODES, useCredentialGovernancePreflight, type GovernanceMode } from './api/credentialGovernanceApi';
import { CredentialGovernancePreflight, acknowledgedCount, owedAcknowledgement } from './CredentialGovernancePreflight';
import { NOTE_MAX, NOTE_MIN, isRise, modeLabel, modeMeaning } from './credentialGovernanceCopy';

const STEM = 'credential-governance-change-dialog';

/** What the dialog hands on: the request, before the reason is asked. */
export interface ChangeDraft {
  readonly target: GovernanceMode;
  readonly note: string;
  readonly acknowledged: number | undefined;
}

export interface CredentialGovernanceChangeDialogProps {
  readonly current: string;
  readonly onClose: () => void;
  readonly onContinue: (draft: ChangeDraft) => void;
}

/** The server counts characters, not UTF-16 units. */
function noteLengthFits(note: string): boolean {
  const length = Array.from(note).length;
  return length >= NOTE_MIN && length <= NOTE_MAX;
}

function ChangeAlerts({
  current,
  target,
}: {
  readonly current: string;
  readonly target: GovernanceMode | undefined;
}): ReactNode {
  if (target === undefined) return null;
  if (!isRise(current, target)) {
    return (
      <Alert severity="warning" data-testid={`${STEM}-lowering`}>
        {t(
          'pages.admin.credentialGovernance.change.lowering',
          'This lowers the mode. A different person must confirm it, and it is recorded as a weakened control in the security audit.',
        )}
      </Alert>
    );
  }
  if (target === 'audit' && current === 'off') {
    return (
      <Alert severity="info" data-testid={`${STEM}-immediate`}>
        {t(
          'pages.admin.credentialGovernance.change.immediate',
          'Off to Audit only applies at once. It refuses nothing and needs no second person.',
        )}
      </Alert>
    );
  }
  return null;
}

export function CredentialGovernanceChangeDialog({
  current,
  onClose,
  onContinue,
}: CredentialGovernanceChangeDialogProps): ReactNode {
  const choices = GOVERNANCE_MODES.filter((mode) => mode !== current);
  const [target, setTarget] = useState<GovernanceMode | undefined>(undefined);
  const [note, setNote] = useState('');
  const [typed, setTyped] = useState('');
  const preflight = useCredentialGovernancePreflight(target);
  const trimmed = note.trim();
  const noteFits = noteLengthFits(trimmed);
  const data = preflight.data;
  const owed = owedAcknowledgement(data);
  const acknowledged = acknowledgedCount(data, typed);
  const ready =
    target !== undefined &&
    data !== undefined &&
    !data.blocked &&
    noteFits &&
    (owed === undefined || acknowledged !== undefined);
  return (
    <BaseModal
      open
      data-testid={STEM}
      title={t('pages.admin.credentialGovernance.change.title', 'Change the credential governance mode')}
      onClose={onClose}
      onConfirm={() => {
        if (ready) onContinue({ target, note: trimmed, acknowledged });
      }}
      actions={{
        confirmText: t('pages.admin.credentialGovernance.change.continue', 'Continue'),
        confirmDisabled: !ready,
      }}
      content={
        <Stack spacing={2} sx={{ pt: 2 }}>
          <TextField
            select
            size="small"
            label={t('pages.admin.credentialGovernance.change.target', 'New mode')}
            value={target ?? ''}
            onChange={(event) => {
              setTarget(event.target.value as GovernanceMode);
              setTyped('');
            }}
            slotProps={{ htmlInput: { 'data-testid': `${STEM}-target` } }}
          >
            {choices.map((mode) => (
              <MenuItem key={mode} value={mode} data-testid={`${STEM}-target-${mode}`}>
                {modeLabel(mode)}
              </MenuItem>
            ))}
          </TextField>
          {target === undefined ? null : (
            <Typography variant="bodyMedium" data-testid={`${STEM}-meaning`}>
              {modeMeaning(target)}
            </Typography>
          )}
          <TextField
            multiline
            minRows={3}
            size="small"
            label={t('pages.admin.credentialGovernance.change.note', 'Change note')}
            helperText={t(
              'pages.admin.credentialGovernance.change.noteHelp',
              '{{min}} to {{max}} characters. It is kept in the history. The audit event holds only its hash.',
              {
                min: NOTE_MIN,
                max: NOTE_MAX,
              },
            )}
            value={note}
            error={note !== '' && !noteFits}
            onChange={(event) => setNote(event.target.value)}
            slotProps={{ htmlInput: { 'data-testid': `${STEM}-note` } }}
          />
          {target === undefined ? null : (
            <CredentialGovernancePreflight target={target} acknowledged={typed} onAcknowledged={setTyped} />
          )}
          <ChangeAlerts current={current} target={target} />
        </Stack>
      }
    />
  );
}
