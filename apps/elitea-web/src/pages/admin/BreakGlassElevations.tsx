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
import Link from '@mui/material/Link';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { Elevation } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, formatDateTime, type DataTableError, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { BREAK_GLASS_ACTION, useConsoleActionAccess } from './breakGlassPermissions';
import { elevationLevelLabel, elevationReasonLabel } from './breakGlassCopy';
import { AdminPager } from './AdminPager';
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

function elevationColumns(): GridTableColumn<Elevation>[] {
  return [
    {
      field: 'person',
      label: t('pages.admin.breakGlass.elevations.column.person', 'Person'),
      width: 'minmax(9rem, 1fr)',
      render: (row) => row.person.name || row.person.email,
    },
    {
      field: 'state',
      label: t('pages.admin.breakGlass.elevations.column.state', 'State'),
      width: 'minmax(8rem, 0.8fr)',
      render: (row) => <StatusChip variant="chip" tone="neutral" label={elevationStateLabel(row.state)} />,
    },
    {
      field: 'reason',
      label: t('pages.admin.breakGlass.elevations.column.reason', 'Reason'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 760,
      render: (row) => elevationReasonLabel(row.reason_code),
    },
    {
      field: 'path',
      label: t('pages.admin.breakGlass.elevations.column.path', 'Path and level'),
      width: 'minmax(10rem, 1.2fr)',
      hideBelow: 900,
      render: (row) =>
        row.level === null
          ? elevationPathLabel(row.path)
          : `${elevationPathLabel(row.path)} · ${elevationLevelLabel(row.level)}`,
    },
    {
      field: 'requested',
      label: t('pages.admin.breakGlass.elevations.column.requested', 'Asked'),
      width: '11rem',
      render: (row) => formatDateTime(row.requested_at),
    },
    {
      field: 'review',
      label: t('pages.admin.breakGlass.elevations.column.review', 'Review'),
      width: '8rem',
      render: (row) => <ReviewLink row={row} />,
    },
  ];
}

const elevationKey = (row: Elevation): string => row.id;

function ElevationTable({
  rows,
  label,
  isLoading,
  isFetching,
  error,
  emptyMessage,
}: {
  readonly rows: readonly Elevation[];
  readonly label: string;
  readonly isLoading?: boolean;
  readonly isFetching?: boolean;
  readonly error?: DataTableError | undefined;
  readonly emptyMessage?: string;
}) {
  return (
    <DataTable
      label={label}
      columns={elevationColumns()}
      rows={rows}
      isLoading={isLoading}
      isFetching={isFetching}
      error={error}
      emptyMessage={emptyMessage}
      getRowKey={elevationKey}
      getRowTestId={() => 'break-glass-elevation'}
      getRowData={(row) => ({ 'data-elevation-id': row.id, 'data-state': row.state })}
      data-testid="break-glass-elevation-table"
    />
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
      <AdminPager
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
      <ElevationTable
        rows={history.data?.rows ?? []}
        label={t('pages.admin.breakGlass.elevations.title', 'Elevations')}
        isLoading={history.isPending}
        isFetching={history.isFetching}
        error={
          history.isError
            ? { message: elevationFailureReason(history.error), onRetry: () => void history.refetch() }
            : undefined
        }
        emptyMessage={t('pages.admin.breakGlass.elevations.empty', 'Nobody has asked for an elevation yet.')}
      />
      {history.data === undefined ? null : (
        <AdminPager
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
