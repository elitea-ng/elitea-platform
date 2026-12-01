/**
 * The break-glass approval queue (ADR-0059 decision 5, "Path 1" step 2;
 * R3.10a, issue 2541): the requests that wait for the caller's answer,
 * oldest first, each with Approve and Deny.
 *
 * The server leaves the caller's own request out of the queue, since nobody
 * answers their own. A caller who also asks sees that request here too, at
 * its place in time, with Approve disabled and the reason: a request that is
 * missing from the queue reads as lost, one that cannot be approved reads as
 * what it is.
 *
 * A request that leaves the queue while the page is open (answered here or
 * elsewhere, or expired) stays where it was, with its outcome
 * (`./breakGlassKeptRows.ts`).
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { Elevation } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { BreakGlassRequestCard } from './BreakGlassRequestCard';
import { useKeptRows } from './breakGlassKeptRows';
import { elevationFailureReason, useOwnElevationRequest, usePendingElevationRequests } from './api/adminBreakGlassApi';

export interface BreakGlassApprovalQueueProps {
  /** Whether the caller can ask too, so that their own waiting request is read. */
  readonly withOwn: boolean;
}

/** The queue's rows and the caller's own waiting request, oldest first. */
function queueRows(
  pending: readonly Elevation[],
  own: Elevation | null | undefined,
): { row: Elevation; own: boolean }[] {
  const rows = pending.map((row) => ({ row, own: false }));
  if (own?.state === 'requested' && !pending.some((row) => row.id === own.id)) rows.push({ row: own, own: true });
  return rows.sort((a, b) => a.row.requested_at.localeCompare(b.row.requested_at));
}

export function BreakGlassApprovalQueue({ withOwn }: BreakGlassApprovalQueueProps): ReactNode {
  const pending = usePendingElevationRequests(true);
  const mine = useOwnElevationRequest(withOwn);
  const rows = useKeptRows(queueRows(pending.data?.rows ?? [], mine.data?.request));
  return (
    <Stack spacing={2} component="section" data-testid="break-glass-queue">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.queue.title', 'Requests waiting for an answer')}
      </Typography>
      {pending.isPending ? <LinearProgress /> : null}
      {pending.isError ? (
        <Alert severity="error" data-testid="break-glass-queue-error">
          {elevationFailureReason(pending.error)}
        </Alert>
      ) : null}
      {pending.isSuccess && rows.length === 0 ? (
        <Typography variant="bodyMedium" color="role.text" data-testid="break-glass-queue-empty">
          {t('pages.admin.breakGlass.queue.empty', 'No request waits for an answer.')}
        </Typography>
      ) : null}
      {rows.map(({ row, own, gone }) => (
        <BreakGlassRequestCard
          key={row.id}
          request={row}
          own={own}
          gone={gone}
          approvalLevel={pending.data?.approval_level}
        />
      ))}
    </Stack>
  );
}
