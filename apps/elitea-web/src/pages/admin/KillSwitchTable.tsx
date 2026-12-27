/**
 * The suspensions table of Admin > Kill switch (issue 4789): the console's
 * shared `DataTable`, with Resume as the row action.
 */
import type { ReactNode } from 'react';

import PlayArrowOutlinedIcon from '@mui/icons-material/PlayArrowOutlined';
import Typography from '@mui/material/Typography';

import { BREAKER_SOURCE, breakerSummary, type ExecutionSuspensionRow } from '@/features/kill-switch';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import {
  DataTable,
  RowActions,
  formatDateTime,
  type DataTableError,
  type GridTableColumn,
} from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { resumeRuleLabel, scopeLabel } from './AdminSuspendDialog';

/** What the suspension covers, in one cell. */
export function suspensionTarget(row: ExecutionSuspensionRow): string {
  switch (row.scope) {
    case 'platform':
      return t('pages.admin.killSwitch.target.platform', 'Every run on the platform');
    case 'project':
      return `${t('pages.admin.killSwitch.target.project', 'Project')} ${row.project_id ?? ''}`;
    case 'agent':
      return `${t('pages.admin.killSwitch.target.project', 'Project')} ${row.project_id ?? ''}, ${t('pages.admin.killSwitch.target.agent', 'agent')} ${row.application_id ?? ''}`;
    case 'toolkit_type':
      return row.toolkit_type ?? '';
    default:
      return row.scope;
  }
}

/** The reason, and for a circuit breaker stop the rule with its observed value and limit. */
function SuspensionReason({ row }: { readonly row: ExecutionSuspensionRow }): ReactNode {
  const summary = breakerSummary(row);
  if (row.source !== BREAKER_SOURCE) return row.reason;
  return (
    <div data-testid={`kill-switch-breaker-${row.id}`}>
      <StatusChip variant="chip" tone="warning" label={t('pages.admin.killSwitch.breakerSource', 'Circuit breaker')} />
      {summary !== undefined && (
        <Typography variant="bodySmall" component="div">
          {summary}
        </Typography>
      )}
      <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
        {row.reason}
      </Typography>
    </div>
  );
}

function suspensionColumns(
  canResume: boolean,
  onResume: (row: ExecutionSuspensionRow) => void,
): GridTableColumn<ExecutionSuspensionRow>[] {
  return [
    {
      field: 'scope',
      label: t('pages.admin.killSwitch.column.scope', 'Scope'),
      width: '8rem',
      render: (row) => scopeLabel(row.scope),
    },
    {
      field: 'target',
      label: t('pages.admin.killSwitch.column.target', 'Target'),
      width: 'minmax(10rem, 1.2fr)',
      render: suspensionTarget,
    },
    {
      field: 'reason',
      label: t('pages.admin.killSwitch.column.reason', 'Reason'),
      width: 'minmax(12rem, 1.6fr)',
      render: (row) => <SuspensionReason row={row} />,
    },
    {
      field: 'created',
      label: t('pages.admin.killSwitch.column.created', 'Suspended'),
      width: '11rem',
      hideBelow: 760,
      render: (row) => formatDateTime(row.created_at),
    },
    {
      field: 'cancelled',
      label: t('pages.admin.killSwitch.column.cancelled', 'Runs cancelled'),
      width: '8rem',
      align: 'right',
      hideBelow: 900,
      render: (row) => String(row.cancelled_runs),
    },
    {
      field: 'resume',
      label: t('pages.admin.killSwitch.column.resume', 'Who can resume'),
      width: 'minmax(10rem, 1fr)',
      hideBelow: 1000,
      render: (row) => (
        <div>
          {resumeRuleLabel(row.resume_requires)}
          {row.active && row.resume_approved_by !== undefined && row.resume_approved_by !== null && (
            <Typography
              variant="bodySmall"
              component="div"
              sx={{ color: 'role.textMuted' }}
              data-testid={`kill-switch-approved-${row.id}`}
            >
              {t('pages.admin.killSwitch.approvedBy', 'Approved by user')} <ShortIds text={row.resume_approved_by} />
            </Typography>
          )}
        </div>
      ),
    },
    {
      field: 'actions',
      label: t('pages.admin.killSwitch.column.actions', 'Actions'),
      width: '7rem',
      align: 'right',
      render: (row) =>
        row.active ? (
          <RowActions
            rowName={`${scopeLabel(row.scope)} ${suspensionTarget(row)}`}
            actions={[
              {
                kind: 'custom',
                label: t('pages.admin.killSwitch.resume', 'Resume'),
                icon: <PlayArrowOutlinedIcon fontSize="small" />,
                disabled: !canResume,
                onClick: () => onResume(row),
              },
            ]}
          />
        ) : (
          t('pages.admin.killSwitch.resumed', 'Resumed')
        ),
    },
  ];
}

export function KillSwitchTable({
  rows,
  isLoading,
  error,
  canResume,
  onResume,
}: {
  readonly rows: readonly ExecutionSuspensionRow[];
  readonly isLoading: boolean;
  readonly error: DataTableError | undefined;
  readonly canResume: boolean;
  readonly onResume: (row: ExecutionSuspensionRow) => void;
}): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.killSwitch.tableLabel', 'Suspensions')}
      columns={suspensionColumns(canResume, onResume)}
      rows={rows}
      getRowKey={(row) => String(row.id)}
      getRowTestId={(row) => `kill-switch-row-${row.id}`}
      isLoading={isLoading}
      error={error}
      emptyMessage={t('pages.admin.killSwitch.empty', 'No suspension is active. Every run is admitted.')}
      data-testid="kill-switch-table"
    />
  );
}
