/**
 * The Console › Tasks table.
 *
 * Column set from the reference (`admin_ui`'s `TasksTable.jsx:28-53`): Task,
 * Task ID, User, Started, Status, actions — plus Kind and Finished, which the
 * reference had no need for.
 *
 * ONE THING THE REFERENCE DOES THAT THIS DOES NOT: it derives the task name by
 * regex out of a stringified Python dict (`meta.match(/'task':\s*'([^']+)'/)`).
 * The server sends `name` as a field here, so there is nothing to parse.
 */
import type { ReactNode } from 'react';

import StopCircleOutlinedIcon from '@mui/icons-material/StopCircleOutlined';

import { t } from '@/shared/i18n';
import { IdText } from '@/shared/ui/IdText';
import { DataTable, RowActions, formatDateTime, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import type { AdminTaskRow } from './api/adminTasksApi';

export interface AdminTasksTableProps {
  readonly rows: readonly AdminTaskRow[];
  readonly isCancelling: boolean;
  readonly onCancel: (row: AdminTaskRow) => void;
  /** Stop is shown but disabled: view-only mode (R3.4b, issue 2613). */
  readonly cancelDisabled?: boolean;
}

/**
 * The chip tone for a status.
 *
 * The three sources use three vocabularies (the runtime plane's upper-case
 * states, the scheduler's, and the evaluation lower-case ones), so this maps
 * them all rather than one. An unmapped status renders as `neutral` — visible
 * and uncoloured, which is the honest answer for a state this page has not been
 * taught about, and better than colouring it green by accident.
 */
function statusTone(status: string): StatusTone {
  switch (status) {
    case 'RUNNING':
    case 'CLAIMED':
    case 'DISPATCHED':
    case 'SETTLING':
    case 'running':
      return 'success';
    case 'FAILED':
    case 'errored':
      return 'danger';
    case 'CANCELLING':
    case 'CANCELLED':
    case 'cancelled':
      return 'warning';
    default:
      return 'neutral';
  }
}

/** An absent timestamp renders as a dash, never as an empty cell. */
function moment(value: string | null): string {
  return formatDateTime(value) || '—';
}

const taskKey = (row: AdminTaskRow): string => `${row.kind}:${row.task_id}`;

function columns(props: AdminTasksTableProps): GridTableColumn<AdminTaskRow>[] {
  return [
    { field: 'name', label: t('pages.admin.tasks.column.name', 'Task'), width: 'minmax(9rem, 1.2fr)' },
    { field: 'kind', label: t('pages.admin.tasks.column.kind', 'Kind'), width: '8rem' },
    {
      field: 'task_id',
      label: t('pages.admin.tasks.column.taskId', 'Task ID'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 1000,
      render: (row) => <IdText id={row.task_id} short copy />,
    },
    {
      field: 'user',
      label: t('pages.admin.tasks.column.user', 'User'),
      width: 'minmax(7rem, 1fr)',
      hideBelow: 760,
      render: (row) => (row.user === '' ? '\u2014' : row.user),
    },
    {
      field: 'started_at',
      label: t('pages.admin.tasks.column.started', 'Started'),
      width: '11rem',
      render: (row) => moment(row.started_at),
    },
    {
      field: 'finished_at',
      label: t('pages.admin.tasks.column.finished', 'Finished'),
      width: '11rem',
      hideBelow: 1100,
      render: (row) => moment(row.finished_at),
    },
    {
      field: 'status',
      label: t('pages.admin.tasks.column.status', 'Status'),
      width: '9rem',
      render: (row) => <StatusChip variant="chip" tone={statusTone(row.status)} label={row.status} />,
    },
    {
      field: 'actions',
      label: t('pages.admin.tasks.column.actions', 'Actions'),
      width: '5rem',
      align: 'right',
      // Rendered only where the server says the cancel would be accepted — see
      // this file's header, and the `cancellable` flag the listing computes per row.
      render: (row) =>
        row.cancellable ? (
          <RowActions
            rowName={row.task_id}
            actions={[
              {
                kind: 'custom',
                label: t('pages.admin.tasks.stop', 'Stop job'),
                icon: <StopCircleOutlinedIcon fontSize="small" />,
                disabled: props.cancelDisabled === true || props.isCancelling,
                onClick: () => props.onCancel(row),
              },
            ]}
          />
        ) : null,
    },
  ];
}

export function AdminTasksTable(props: AdminTasksTableProps): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.tasks.tableLabel', 'Background jobs')}
      columns={columns(props)}
      rows={props.rows}
      getRowKey={taskKey}
      getRowTestId={(row) => `admin-task-${row.task_id}`}
      emptyMessage={t('pages.admin.tasks.empty', 'No background jobs match these filters.')}
      data-testid="admin-tasks-table"
    />
  );
}
