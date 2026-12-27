/**
 * The revert list (ADR-0059 decision 5, "Review after use"; R2.9a; R3.11,
 * issue 2542): an `unauthorized` review opens one entry per flagged change
 * of the elevation, for the platform administrators. The platform reverts
 * nothing by itself: an administrator undoes the change where it was made and
 * marks the entry handled here.
 *
 * Two places show it: the review of the elevation (its own entries, in the
 * review) and the Break-glass page (every entry, `GET /console/access/reverts`,
 * for a holder of `access.breakglass.manage`). Mark handled is shown to a
 * holder of that permission; the server refuses it to anyone else and under
 * an elevation.
 */
import { useState, type ReactNode } from 'react';

import Button from '@mui/material/Button';
import FormControlLabel from '@mui/material/FormControlLabel';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { ElevationRevert } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, formatDateTime, type DataTableError, type GridTableColumn } from '@/shared/ui/grid-table';

import { formatTimestamp } from './auditFormat';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { useAdminWritable, useAdminWriteControl } from './adminWriteAccess';
import { ADMIN_ITEM } from './adminItemIds';
import { AdminPager } from './AdminPager';
import { BREAK_GLASS_ACTION, useConsoleActionAccess } from './breakGlassPermissions';
import { elevationFailureReason } from './api/adminBreakGlassApi';
import {
  BREAK_GLASS_PAGE_SIZE,
  useElevationReverts,
  useMarkElevationRevertHandled,
} from './api/adminBreakGlassReviewApi';

function HandledCell({ entry, canMark }: { readonly entry: ElevationRevert; readonly canMark: boolean }) {
  const access = useAdminWritable(ADMIN_ITEM.breakGlass);
  const control = useAdminWriteControl();
  const mark = access.guard(useMarkElevationRevertHandled());
  if (entry.handled_at !== null) {
    return (
      <Typography variant="bodySmall" data-testid="break-glass-revert-handled">
        {t('pages.admin.breakGlass.reverts.handledBy', 'Handled by {{person}} on {{at}}', {
          person: entry.handled_by?.name ?? '—',
          at: formatTimestamp(entry.handled_at),
        })}
      </Typography>
    );
  }
  if (!canMark) return t('pages.admin.breakGlass.reverts.open', 'Open');
  return (
    <Stack spacing={0.5} sx={{ alignItems: 'flex-start' }}>
      <Button
        size="small"
        variant="elitea"
        color="secondary"
        disabled={control.disabled || mark.isPending}
        data-testid="break-glass-revert-mark"
        onClick={() => mark.mutate(entry.id)}
      >
        {t('pages.admin.breakGlass.reverts.mark', 'Mark handled')}
      </Button>
      {mark.isError ? (
        <Typography variant="bodySmall" color="error" data-testid="break-glass-revert-mark-error">
          {elevationFailureReason(mark.error)}
        </Typography>
      ) : null}
    </Stack>
  );
}

function revertColumns(canMark: boolean): GridTableColumn<ElevationRevert>[] {
  return [
    {
      field: 'change',
      label: t('pages.admin.breakGlass.reverts.column.change', 'Change'),
      width: 'minmax(10rem, 1.4fr)',
      render: (entry) => (
        <div>
          <Typography variant="bodyMedium" component="div">
            {entry.change.action}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
            {formatDateTime(entry.change.at)}
          </Typography>
        </div>
      ),
    },
    {
      field: 'holder',
      label: t('pages.admin.breakGlass.reverts.column.holder', 'Made by'),
      width: 'minmax(9rem, 1fr)',
      render: (entry) => entry.holder.name || entry.holder.email,
    },
    {
      field: 'opened',
      label: t('pages.admin.breakGlass.reverts.column.opened', 'Opened'),
      width: '11rem',
      hideBelow: 760,
      render: (entry) => formatDateTime(entry.opened_at),
    },
    {
      field: 'handled',
      label: t('pages.admin.breakGlass.reverts.column.handled', 'Handled'),
      width: 'minmax(10rem, 1fr)',
      render: (entry) => <HandledCell entry={entry} canMark={canMark} />,
    },
  ];
}

const revertKey = (entry: ElevationRevert): string => entry.id;

/** The entries as a table: the change, the holder, when the entry opened, and its handling. */
export function BreakGlassRevertTable({
  rows,
  isLoading,
  isFetching,
  error,
  emptyMessage,
}: {
  readonly rows: readonly ElevationRevert[];
  readonly isLoading?: boolean;
  readonly isFetching?: boolean;
  readonly error?: DataTableError | undefined;
  readonly emptyMessage?: string;
}): ReactNode {
  const canMark = useConsoleActionAccess().mayUse(BREAK_GLASS_ACTION.manage);
  return (
    <DataTable
      label={t('pages.admin.breakGlass.reverts.label', 'Revert list')}
      columns={revertColumns(canMark)}
      rows={rows}
      isLoading={isLoading}
      isFetching={isFetching}
      error={error}
      emptyMessage={emptyMessage}
      getRowKey={revertKey}
      getRowTestId={() => 'break-glass-revert'}
      getRowData={(entry) => ({ 'data-revert-id': entry.id })}
      data-testid="break-glass-reverts"
    />
  );
}

/** The Break-glass page's revert list, open entries by default, paged. */
export function BreakGlassRevertList(): ReactNode {
  const [all, setAll] = useState(false);
  const [offset, setOffset] = useState(0);
  const reverts = useElevationReverts(true, !all, offset);
  return (
    <Stack spacing={1.5} component="section" id="reverts" data-testid="break-glass-revert-list">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.reverts.title', 'Revert list')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.breakGlass.reverts.description',
          'The flagged changes of elevations reviewed as unauthorized. Undo each change where it was made, then mark it handled.',
        )}
      </Typography>
      <FormControlLabel
        control={
          <BaseCheckbox
            checked={all}
            onChange={(event) => {
              setAll(event.target.checked);
              setOffset(0);
            }}
          />
        }
        label={t('pages.admin.breakGlass.reverts.showHandled', 'Show handled entries too')}
      />
      <BreakGlassRevertTable
        rows={reverts.data?.rows ?? []}
        isLoading={reverts.isPending}
        isFetching={reverts.isFetching}
        error={
          reverts.isError
            ? { message: elevationFailureReason(reverts.error), onRetry: () => void reverts.refetch() }
            : undefined
        }
        emptyMessage={t('pages.admin.breakGlass.reverts.empty', 'Nothing to revert.')}
      />
      {reverts.data === undefined ? null : (
        <AdminPager
          offset={offset}
          pageSize={BREAK_GLASS_PAGE_SIZE}
          shown={reverts.data.rows.length}
          total={reverts.data.total}
          onOffset={setOffset}
          testId="break-glass-reverts-pager"
        />
      )}
    </Stack>
  );
}
