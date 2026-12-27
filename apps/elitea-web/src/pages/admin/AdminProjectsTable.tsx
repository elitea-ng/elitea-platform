/**
 * The project table for the admin Projects page (unit A14).
 *
 * Reference: `frontends/admin_ui/frontend/src/pages/ProjectsPage/ProjectsTable.jsx`
 * (read-only). This is a rewrite, not a copy: the console's shared
 * `DataTable` (issue 4789), as `./AdminUsersTable`. The order is the server's:
 * a click on a header sends the field and direction to the page.
 *
 * ## Row selection feeds the one destructive control on the page
 *
 * The checkbox column exists to arm `Projects.tsx`'s bulk delete, which reaches
 * `DELETE /projects/project/administration/{id}` — the provisioning pipeline in
 * reverse, ending in `DROP SCHEMA p_<id> CASCADE`. Selection is therefore
 * rendered ONLY when the page passes `onSelectionChange`, which it does only
 * for an operator whose config advertises the delete permission. An operator
 * who cannot delete gets no checkboxes rather than checkboxes that arm nothing.
 *
 * There is deliberately no per-row bin. One destructive path, one confirmation
 * dialog, one place that lists what is about to be destroyed — a second entry
 * point would be a second chance to skip that list.
 */
import { memo, useMemo } from 'react';

import BlockOutlinedIcon from '@mui/icons-material/BlockOutlined';
import CheckCircleOutlinedIcon from '@mui/icons-material/CheckCircleOutlined';
import CloudOutlinedIcon from '@mui/icons-material/CloudOutlined';
import PersonAddAlt1OutlinedIcon from '@mui/icons-material/PersonAddAlt1Outlined';
import TimelineOutlinedIcon from '@mui/icons-material/TimelineOutlined';

import { t } from '@/shared/i18n';
import { IdText } from '@/shared/ui/IdText';
import { StatusChip } from '@/shared/ui/status-chip';
import {
  DataTable,
  RowActions,
  type DataTableError,
  type GridTableColumn,
  type GridTableSort,
  type RowAction,
} from '@/shared/ui/grid-table';

import { PROJECT_STATUS_TONE, projectStatusLabel } from './adminProjectsStatus';
import { ADMIN_ACTION } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';
import type { AdminProjectRow } from './api/adminProjectsApi';

export interface AdminProjectsTableProps {
  projects: readonly AdminProjectRow[];
  isLoading: boolean;
  sortField: string;
  sortDirection: 'asc' | 'desc';
  onSort: (field: string, direction: 'asc' | 'desc') => void;
  /** Absent ⇒ the control is not rendered at all (this user may not write). */
  onToggleSuspended: ((project: AdminProjectRow) => void) | undefined;
  onOpenMembers: ((project: AdminProjectRow) => void) | undefined;
  /** Always present: the activity drawer is a read. */
  onOpenActivity: (project: AdminProjectRow) => void;
  /** The project's Send to cloud switch. Absent ⇒ no control (callers that only pick projects). */
  onOpenCloudExecutor?: ((project: AdminProjectRow) => void) | undefined;
  /** Ids whose mutation is in flight — their per-row controls are disabled. */
  pendingIds: ReadonlySet<string>;
  /** The currently selected ids. Meaningless without `onSelectionChange`. */
  selectedIds: readonly string[];
  /** Absent ⇒ no checkbox column at all (this user may not delete). */
  onSelectionChange: ((ids: string[]) => void) | undefined;
  /** The list failed to load: the message and the way to ask again. */
  error?: DataTableError | undefined;
}

/**
 * The storage a project's cloud copies use, in binary units. `—` when the
 * server did not send the field.
 */
export function formatWorkspaceBytes(bytes: number | undefined): string {
  if (bytes === undefined || !Number.isFinite(bytes) || bytes < 0) return '—';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return unit === 0 ? `${value} B` : `${value.toFixed(value < 10 ? 1 : 0)} ${units[unit]}`;
}

const projectId = (project: AdminProjectRow): string => project.id;

export const AdminProjectsTable = memo(function AdminProjectsTable(props: AdminProjectsTableProps) {
  const {
    projects,
    isLoading,
    sortField,
    sortDirection,
    onSort,
    onToggleSuspended,
    onOpenMembers,
    onOpenActivity,
    onOpenCloudExecutor,
    pendingIds,
    selectedIds,
    onSelectionChange,
    error,
  } = props;
  // View-only mode (R3.4b, issue 2613): the writes are disabled, not hidden.
  const viewOnly = useAdminActionControl(ADMIN_ACTION.projectsEdit).disabled;
  const deleteDisabled = useAdminActionControl(ADMIN_ACTION.projectDelete).disabled;

  const sort: GridTableSort | undefined = sortField ? { field: sortField, direction: sortDirection } : undefined;

  const columns: GridTableColumn<AdminProjectRow>[] = useMemo(
    () => [
      {
        field: 'name',
        label: t('pages.admin.projects.column.name', 'Name'),
        width: 'minmax(9rem, 1.2fr)',
        sortable: true,
      },
      {
        field: 'id',
        label: t('pages.admin.projects.column.id', 'ID'),
        width: '9rem',
        sortable: true,
        hideBelow: 820,
        render: (project) => <IdText id={project.id} short copy data-testid="admin-project-id" />,
      },
      {
        field: 'owner_name',
        label: t('pages.admin.projects.column.owner', 'Owner'),
        width: 'minmax(8rem, 1fr)',
        // Not on the server's sort allow-list (`sortableProjectColumns`), and an
        // unknown `sort_by` there falls back to `name` — a header that silently
        // sorted by something else is worse than one that does not sort.
        render: (project) => project.owner_name || '—',
      },
      {
        field: 'admin_names',
        label: t('pages.admin.projects.column.admins', 'Admins'),
        width: 'minmax(8rem, 1fr)',
        hideBelow: 700,
        render: (project) => (project.admin_names.length > 0 ? project.admin_names.join(', ') : '—'),
      },
      {
        field: 'workspace_bytes',
        label: t('pages.admin.projects.column.workspaceBytes', 'Cloud copies'),
        width: '8rem',
        align: 'right',
        // On the server's sort allow-list (`sortableProjectColumns`).
        sortable: true,
        hideBelow: 960,
        render: (project) => (
          <span data-testid="admin-project-workspace-bytes">{formatWorkspaceBytes(project.workspace_bytes)}</span>
        ),
      },
      {
        field: 'status',
        label: t('pages.admin.projects.column.status', 'Status'),
        width: '7.5rem',
        sortable: true,
        render: (project) => (
          <StatusChip
            variant="chip"
            tone={PROJECT_STATUS_TONE[project.status]}
            label={projectStatusLabel(project.status)}
          />
        ),
      },
      {
        field: 'actions',
        label: t('pages.admin.projects.column.actions', 'Actions'),
        width: '9.5rem',
        align: 'right',
        render: (project) => {
          const busy = viewOnly || pendingIds.has(project.id);
          const actions: RowAction[] = [];
          if (onOpenMembers) {
            actions.push({
              kind: 'custom',
              label: t('pages.admin.projects.action.members', 'Manage project member'),
              icon: <PersonAddAlt1OutlinedIcon fontSize="small" />,
              disabled: viewOnly,
              onClick: () => onOpenMembers(project),
            });
          }
          if (onToggleSuspended) {
            actions.push({
              kind: 'custom',
              label: project.suspended
                ? t('pages.admin.projects.action.unsuspend', 'Unsuspend project')
                : t('pages.admin.projects.action.suspend', 'Suspend project'),
              icon: project.suspended ? (
                <CheckCircleOutlinedIcon fontSize="small" color="success" />
              ) : (
                <BlockOutlinedIcon fontSize="small" />
              ),
              disabled: busy,
              onClick: () => onToggleSuspended(project),
            });
          }
          actions.push({
            kind: 'custom',
            label: t('pages.admin.projects.action.activity', 'Project activity'),
            icon: <TimelineOutlinedIcon fontSize="small" />,
            onClick: () => onOpenActivity(project),
          });
          if (onOpenCloudExecutor) {
            actions.push({
              kind: 'custom',
              label: t('features.cloudExecutorSwitch.admin.action', 'Send to cloud (cloud executor)'),
              icon: <CloudOutlinedIcon fontSize="small" />,
              onClick: () => onOpenCloudExecutor(project),
            });
          }
          return <RowActions rowName={project.name} actions={actions} />;
        },
      },
    ],
    [onToggleSuspended, onOpenMembers, onOpenActivity, onOpenCloudExecutor, pendingIds, viewOnly],
  );

  const selection = useMemo(
    () =>
      onSelectionChange === undefined
        ? undefined
        : {
            selectedKeys: selectedIds,
            onChange: onSelectionChange,
            isSelectable: () => !deleteDisabled,
            getLabel: (project: AdminProjectRow) =>
              t('pages.admin.projects.selectRow', 'Select {{name}}', { name: project.name }),
            selectAllLabel: t('pages.admin.projects.selectAll', 'Select all projects on this page'),
          },
    [onSelectionChange, selectedIds, deleteDisabled],
  );

  return (
    <DataTable
      label={t('pages.admin.projects.tableLabel', 'Projects')}
      columns={columns}
      rows={projects}
      getRowKey={projectId}
      isLoading={isLoading && projects.length === 0}
      isFetching={isLoading && projects.length > 0}
      error={error}
      emptyMessage={t('pages.admin.projects.empty', 'No projects')}
      sort={sort}
      onSort={(field) => onSort(field, field === sortField && sortDirection === 'asc' ? 'desc' : 'asc')}
      selection={selection}
      isRowMuted={(project) => project.suspended}
      data-testid="admin-projects-table"
    />
  );
});
