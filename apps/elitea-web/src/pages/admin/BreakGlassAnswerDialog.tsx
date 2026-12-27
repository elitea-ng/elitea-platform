/**
 * The confirmation of one answer to a break-glass request (ADR-0059 decision
 * 5, "Path 1" step 2; R3.10a, issue 2541).
 *
 * An approval names, before the approver confirms, the level it gives: the
 * approver's own (decision 5, step 3), as the server read it for the queue.
 * A denial asks for its reason code, which the requester reads.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import type { Elevation } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { ELEVATION_DENIAL_CODES, elevationDenialLabel, elevationLevelLabel } from './breakGlassCopy';

export interface BreakGlassAnswerDialogProps {
  /** `approve` or `deny` while the dialog is open; `null` when it is closed. */
  readonly mode: 'approve' | 'deny' | null;
  readonly request: Elevation;
  /** The level the caller's approval gives; `undefined` while unknown. */
  readonly approvalLevel: string | undefined;
  readonly busy: boolean;
  readonly error: string | undefined;
  readonly onClose: () => void;
  readonly onApprove: () => void;
  readonly onDeny: (reasonCode: string) => void;
}

function ApproveContent({ request, approvalLevel }: Pick<BreakGlassAnswerDialogProps, 'request' | 'approvalLevel'>) {
  return (
    <Typography variant="bodyMedium" data-testid="break-glass-approve-level">
      {approvalLevel === undefined
        ? t(
            'pages.admin.breakGlass.answer.approveUnknownLevel',
            '{{name}} gets your own level for {{minutes}} minutes, in the browser session that asked.',
            { name: request.person.name, minutes: request.duration_minutes ?? 0 },
          )
        : t(
            'pages.admin.breakGlass.answer.approveLevel',
            '{{name}} gets the {{level}} level for {{minutes}} minutes, in the browser session that asked. The level is your own.',
            {
              name: request.person.name,
              level: elevationLevelLabel(approvalLevel),
              minutes: request.duration_minutes ?? 0,
            },
          )}
    </Typography>
  );
}

function DenyContent({
  reasonCode,
  onChange,
}: {
  readonly reasonCode: string;
  readonly onChange: (code: string) => void;
}) {
  return (
    <TextField
      select
      fullWidth
      size="small"
      label={t('pages.admin.breakGlass.answer.denyReason', 'Reason for the denial')}
      value={reasonCode}
      onChange={(event) => onChange(event.target.value)}
      data-testid="break-glass-deny-reason"
    >
      {ELEVATION_DENIAL_CODES.map((code) => (
        <MenuItem key={code} value={code}>
          {elevationDenialLabel(code)}
        </MenuItem>
      ))}
    </TextField>
  );
}

export function BreakGlassAnswerDialog(props: BreakGlassAnswerDialogProps): ReactNode {
  const { mode, request, approvalLevel, busy, error, onClose, onApprove, onDeny } = props;
  const [reasonCode, setReasonCode] = useState<string>(ELEVATION_DENIAL_CODES[0]);
  const approving = mode === 'approve';
  return (
    <BaseModal
      open={mode !== null}
      data-testid="break-glass-answer-dialog"
      title={
        approving
          ? t('pages.admin.breakGlass.answer.approveTitle', 'Approve the elevation?')
          : t('pages.admin.breakGlass.answer.denyTitle', 'Deny the request?')
      }
      onClose={onClose}
      onConfirm={() => (approving ? onApprove() : onDeny(reasonCode))}
      content={
        <Stack spacing={2}>
          {approving ? (
            <ApproveContent request={request} approvalLevel={approvalLevel} />
          ) : (
            <DenyContent reasonCode={reasonCode} onChange={setReasonCode} />
          )}
          {error === undefined ? null : (
            <Alert severity="error" data-testid="break-glass-answer-error">
              {error}
            </Alert>
          )}
        </Stack>
      }
      actions={{
        confirmText: approving
          ? t('pages.admin.breakGlass.answer.approve', 'Approve')
          : t('pages.admin.breakGlass.answer.deny', 'Deny'),
        alarm: approving,
        confirming: busy,
      }}
    />
  );
}
