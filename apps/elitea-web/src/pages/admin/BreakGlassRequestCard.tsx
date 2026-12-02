/**
 * One break-glass request waiting for an answer (ADR-0059 decision 5, "Path
 * 1" step 2; R3.10a, issue 2541): who asks, why, for how long, the time left
 * to answer, and Approve and Deny.
 *
 * The approval queue and the approval page (the link of the request e-mail)
 * both render it, so the page an approver opens on a phone is this card. It
 * wraps at any width: nothing in it is wider than its text.
 *
 * Nobody approves their own request. On the caller's own request Approve and
 * Deny are disabled and the card says why; the server refuses it anyway
 * (`elevation_own_request`).
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { Elevation } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { useAdminWritable, useAdminWriteControl } from './adminWriteAccess';
import { ADMIN_ITEM } from './adminItemIds';
import { BreakGlassAnswerDialog } from './BreakGlassAnswerDialog';
import { elevationFailureReason, useAnswerElevationRequest } from './api/adminBreakGlassApi';
import { elevationLevelLabel, elevationReasonLabel, formatTimeLeft } from './breakGlassCopy';

export interface BreakGlassRequestCardProps {
  readonly request: Elevation;
  /** The level the caller's approval gives (the queue's `approval_level`); `undefined` while unknown. */
  readonly approvalLevel: string | undefined;
  /** The caller's own request: it can be read here, never answered. */
  readonly own: boolean;
  /** The request left the list the page reads: it takes no answer any more. */
  readonly gone?: boolean;
}

function RequestFacts({ request }: { readonly request: Elevation }) {
  return (
    <Stack spacing={1} sx={{ minWidth: 0 }}>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}>
        <Typography variant="headingSmall" component="h3" sx={{ overflowWrap: 'anywhere' }}>
          {request.person.name}
        </Typography>
        <Chip
          size="small"
          label={elevationReasonLabel(request.reason_code)}
          data-testid="break-glass-request-reason-code"
        />
      </Box>
      <Typography variant="bodySmall" color="role.text" sx={{ overflowWrap: 'anywhere' }}>
        {request.person.email}
      </Typography>
      <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere', whiteSpace: 'pre-wrap' }}>
        {request.reason ?? t('pages.admin.breakGlass.request.reasonWithheld', 'The reason is not shown to you.')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.breakGlass.request.facts',
          '{{minutes}} minutes · ticket {{ticket}} · {{left}} left to answer',
          {
            minutes: request.duration_minutes ?? 0,
            ticket: request.ticket ?? t('pages.admin.breakGlass.request.noTicket', 'none'),
            left: formatTimeLeft(request.time_left_seconds),
          },
        )}
      </Typography>
    </Stack>
  );
}

function GoneNotice() {
  return (
    <Alert severity="info" data-testid="break-glass-request-gone-note">
      {t(
        'pages.admin.breakGlass.requestPage.gone',
        'This request no longer waits for an answer: somebody answered it, or it expired.',
      )}
    </Alert>
  );
}

interface CardNoticesProps {
  readonly approvalLevel: string | undefined;
  readonly own: boolean;
  readonly gone: boolean;
  readonly answered: Elevation | undefined;
}

/** What the card says above its buttons: the level, why it takes no answer, or the answer given. */
function CardNotices({ approvalLevel, own, gone, answered }: CardNoticesProps): ReactNode {
  return (
    <>
      {approvalLevel === undefined ? null : (
        <Typography variant="bodySmall" data-testid="break-glass-approval-level">
          {t('pages.admin.breakGlass.request.approvalGives', 'Your approval gives the {{level}} level.', {
            level: elevationLevelLabel(approvalLevel),
          })}
        </Typography>
      )}
      {own ? (
        <Alert severity="info" data-testid="break-glass-own-request">
          {t(
            'pages.admin.breakGlass.request.own',
            'This is your own request. You cannot approve it: a second person must.',
          )}
        </Alert>
      ) : null}
      {gone ? <GoneNotice /> : null}
      {answered === undefined ? null : (
        <Alert severity="success" data-testid="break-glass-request-answered">
          {answered.state === 'approved'
            ? t('pages.admin.breakGlass.request.approved', 'Approved. The person can now start the elevation.')
            : t('pages.admin.breakGlass.request.denied', 'Denied. The person sees the reason.')}
        </Alert>
      )}
    </>
  );
}

export function BreakGlassRequestCard({
  request,
  approvalLevel,
  own,
  gone = false,
}: BreakGlassRequestCardProps): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.breakGlass);
  const control = useAdminWriteControl();
  const answer = access.guard(useAnswerElevationRequest());
  const [mode, setMode] = useState<'approve' | 'deny' | null>(null);
  const answered = answer.isSuccess ? answer.data : undefined;
  // Gone with no answer of this page: answered elsewhere, or expired.
  const goneElsewhere = gone && answered === undefined && answer.isIdle;
  const disabled = own || control.disabled || answered !== undefined || goneElsewhere;
  const close = (): void => {
    setMode(null);
    answer.reset();
  };
  const send = (reasonCode?: string): void => {
    answer.mutate(
      reasonCode === undefined ? { id: request.id, approve: true } : { id: request.id, approve: false, reasonCode },
      { onSuccess: () => setMode(null) },
    );
  };
  return (
    <Paper variant="outlined" sx={{ padding: 2 }} data-testid={`break-glass-request-${request.id}`}>
      <Stack spacing={1.5}>
        <RequestFacts request={request} />
        <CardNotices
          approvalLevel={own ? undefined : approvalLevel}
          own={own}
          gone={goneElsewhere}
          answered={answered}
        />
        <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
          <Button
            variant="elitea"
            color="primary"
            size="small"
            disabled={disabled}
            data-testid="break-glass-approve"
            onClick={() => setMode('approve')}
          >
            {t('pages.admin.breakGlass.answer.approve', 'Approve')}
          </Button>
          <Button
            variant="elitea"
            color="tertiary"
            size="small"
            disabled={disabled}
            data-testid="break-glass-deny"
            onClick={() => setMode('deny')}
          >
            {t('pages.admin.breakGlass.answer.deny', 'Deny')}
          </Button>
        </Box>
      </Stack>
      <BreakGlassAnswerDialog
        mode={mode}
        request={request}
        approvalLevel={approvalLevel}
        busy={answer.isPending}
        error={answer.isError ? elevationFailureReason(answer.error) : undefined}
        onClose={close}
        onApprove={() => send()}
        onDeny={(code) => send(code)}
      />
    </Paper>
  );
}
