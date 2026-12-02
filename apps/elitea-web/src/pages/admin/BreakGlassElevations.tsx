/**
 * The elevations on the Break-glass page (ADR-0059 decision 5, "Review after
 * use"; R3.11, issue 2542): the reviews that wait for the caller, then every
 * request and elevation of the ledger with its state (active, ended,
 * `review_pending`, reviewed, `unreviewed_no_reviewer`, ...), newest first.
 * An elevation that ended links its review.
 *
 * The queue is the server's (`awaiting_review=true`: the reviewers recorded
 * when each elevation ended), so the page never decides who may review.
 */
import { useState, type ReactNode } from 'react';

import { Link as RouterLink } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import Chip from '@mui/material/Chip';
import LinearProgress from '@mui/material/LinearProgress';
import Link from '@mui/material/Link';
import Stack from '@mui/material/Stack';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import type { Elevation } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { formatTimestamp } from './auditFormat';
import { BREAK_GLASS_ACTION, useConsoleActionAccess } from './breakGlassPermissions';
import { elevationLevelLabel, elevationReasonLabel } from './breakGlassCopy';
import { BreakGlassPager } from './BreakGlassPager';
import { REVIEWABLE_STATES, elevationPathLabel, elevationStateLabel } from './breakGlassReviewCopy';
import { elevationFailureReason } from './api/adminBreakGlassApi';
import { BREAK_GLASS_PAGE_SIZE, useElevationHistory, useElevationReviewQueue } from './api/adminBreakGlassReviewApi';

/** Where an elevation's review is. */
export function elevationReviewPath(id: string): string {
  return `/break-glass/reviews/${encodeURIComponent(id)}`;
}

function ReviewLink({ row }: { readonly row: Elevation }) {
  const access = useConsoleActionAccess();
  // The review route answers holders of access.breakglass.review only.
  if (!REVIEWABLE_STATES.has(row.state) || !access.mayUse(BREAK_GLASS_ACTION.review)) return '—';
  return (
    <Link component={RouterLink} to={elevationReviewPath(row.id)} data-testid={`break-glass-review-link-${row.id}`}>
      {t('pages.admin.breakGlass.elevations.openReview', 'Open review')}
    </Link>
  );
}

function ElevationTable({ rows, label }: { readonly rows: readonly Elevation[]; readonly label: string }) {
  return (
    <TableContainer>
      <Table size="small" aria-label={label}>
        <TableHead>
          <TableRow>
            <TableCell>{t('pages.admin.breakGlass.elevations.column.person', 'Person')}</TableCell>
            <TableCell>{t('pages.admin.breakGlass.elevations.column.state', 'State')}</TableCell>
            <TableCell>{t('pages.admin.breakGlass.elevations.column.reason', 'Reason')}</TableCell>
            <TableCell>{t('pages.admin.breakGlass.elevations.column.path', 'Path and level')}</TableCell>
            <TableCell>{t('pages.admin.breakGlass.elevations.column.requested', 'Asked')}</TableCell>
            <TableCell>{t('pages.admin.breakGlass.elevations.column.review', 'Review')}</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {rows.map((row) => (
            <TableRow key={row.id} data-testid="break-glass-elevation" data-elevation-id={row.id} data-state={row.state}>
              <TableCell sx={{ overflowWrap: 'anywhere' }}>{row.person.name || row.person.email}</TableCell>
              <TableCell>
                <Chip size="small" label={elevationStateLabel(row.state)} />
              </TableCell>
              <TableCell>{elevationReasonLabel(row.reason_code)}</TableCell>
              <TableCell>
                {row.level === null
                  ? elevationPathLabel(row.path)
                  : `${elevationPathLabel(row.path)} · ${elevationLevelLabel(row.level)}`}
              </TableCell>
              <TableCell>{formatTimestamp(row.requested_at)}</TableCell>
              <TableCell>
                <ReviewLink row={row} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </TableContainer>
  );
}

/** The reviews that wait for the caller; nothing when there are none. */
export function BreakGlassReviewQueue(): ReactNode {
  const [offset, setOffset] = useState(0);
  const queue = useElevationReviewQueue(true, offset);
  if (queue.isError) {
    return (
      <Alert severity="error" data-testid="break-glass-review-queue-error">
        {elevationFailureReason(queue.error)}
      </Alert>
    );
  }
  if (queue.data === undefined || queue.data.total === 0) return null;
  return (
    <Stack spacing={1} component="section" id="reviews" data-testid="break-glass-review-queue">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.elevations.waiting', 'Waiting for your review ({{count}})', {
          count: queue.data.total,
        })}
      </Typography>
      <ElevationTable
        rows={queue.data.rows}
        label={t('pages.admin.breakGlass.elevations.waitingLabel', 'Elevations waiting for your review')}
      />
      <BreakGlassPager
        offset={offset}
        pageSize={BREAK_GLASS_PAGE_SIZE}
        shown={queue.data.rows.length}
        total={queue.data.total}
        onOffset={setOffset}
        testId="break-glass-review-queue-pager"
      />
    </Stack>
  );
}

/** Every request and elevation, newest first, paged. */
export function BreakGlassElevationHistory(): ReactNode {
  const [offset, setOffset] = useState(0);
  const history = useElevationHistory(true, offset);
  return (
    <Stack spacing={1} component="section" data-testid="break-glass-elevations">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.elevations.title', 'Elevations')}
      </Typography>
      {history.isPending ? <LinearProgress /> : null}
      {history.isError ? (
        <Alert severity="error" data-testid="break-glass-elevations-error">
          {elevationFailureReason(history.error)}
        </Alert>
      ) : null}
      {history.data?.rows.length === 0 ? (
        <Typography variant="bodySmall" data-testid="break-glass-elevations-empty">
          {t('pages.admin.breakGlass.elevations.empty', 'Nobody has asked for an elevation yet.')}
        </Typography>
      ) : null}
      {history.data === undefined || history.data.rows.length === 0 ? null : (
        <ElevationTable rows={history.data.rows} label={t('pages.admin.breakGlass.elevations.title', 'Elevations')} />
      )}
      {history.data === undefined ? null : (
        <BreakGlassPager
          offset={offset}
          pageSize={BREAK_GLASS_PAGE_SIZE}
          shown={history.data.rows.length}
          total={history.data.total}
          onOffset={setOffset}
          testId="break-glass-elevations-pager"
        />
      )}
    </Stack>
  );
}
