/**
 * The global user table for the admin Users page (unit A14), on the console's
 * shared `DataTable` (issue 4789). The order is the server's: a click on a
 * header sends the field and direction to the page, which asks again.
 *
 * Two behavioural corrections to the reference, both deliberate:
 *
 *  1. Status/suspend read `suspended` (boolean), not `status === 'suspended'`.
 *     `auth_core__user` has no `status` column and no response has ever carried
 *     one, so the reference's chip was permanently "Active" and its toggle
 *     permanently computed "suspend".
 *  2. The roles picker (`./AdminUserRolesSelect`) shows every administration
 *     role of a person and assigns a set (ADR-0059 R0.8c). It disables
 *     nothing for the caller's permissions: the server refuses a role the
 *     caller may not give or take, and the page shows its message.
 */
import { memo, useMemo } from 'react';

import BlockOutlinedIcon from '@mui/icons-material/BlockOutlined';
import CheckCircleOutlinedIcon from '@mui/icons-material/CheckCircleOutlined';
import DevicesOutlinedIcon from '@mui/icons-material/DevicesOutlined';
import TimelineOutlinedIcon from '@mui/icons-material/TimelineOutlined';

import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';
import {
  DataTable,
  type DataTableError,
  RowActions,
  formatDateTime,
  type GridTableColumn,
  type GridTableSort,
  type RowAction,
} from '@/shared/ui/grid-table';

import { AdminUserRolesSelect } from './AdminUserRolesSelect';
import { ADMIN_ACTION } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';
import type { AdministrationRole } from './api/adminRoleOptionsApi';
import type { AdminUserRow } from './api/adminUsersApi';

/**
 * The per-row controls. `undefined` ⇒ that control is not rendered at all —
 * "this tab has no delete" and "this operator may not delete" collapse into one
 * representation and so cannot disagree with each other.
 */
export interface AdminUserRowActions {
  /** Saves the person's whole set of administration roles (`role_names`). */
  readonly onSetAdminRoles: ((userId: string, roleNames: string[]) => void) | undefined;
  readonly onToggleSuspended: ((user: AdminUserRow) => void) | undefined;
  readonly onDelete: ((userIds: string[]) => void) | undefined;
  /** Always present: activity is a READ, so it exists on every tab. */
  readonly onOpenActivity: (user: AdminUserRow) => void;
  /**
   * Opens the native device drawer (ADR-0025 WP3). Optional: the page offers it
   * only to an operator holding the permission the device routes require.
   */
  readonly onOpenDevices?: ((user: AdminUserRow) => void) | undefined;
}

export interface AdminUsersTableProps {
  users: readonly AdminUserRow[];
  isLoading: boolean;
  selectedIds: readonly string[];
  onSelectionChange: ((ids: string[]) => void) | undefined;
  sortField: string;
  sortDirection: 'asc' | 'desc';
  onSort: (field: string, direction: 'asc' | 'desc') => void;
  /**
   * The per-row controls, as ONE object rather than four sibling props.
   *
   * Grouped because the §3.5 component-props budget is 12 and the flat form
   * reached 13 when the activity control became live. They are the coherent
   * set to group: every one of them acts on a single row, and the page builds
   * them together. It must be a MEMOISED object — this component is `memo`'d
   * and `columns` is a `useMemo` over it, so a fresh literal per render would
   * defeat both.
   */
  rowActions: AdminUserRowActions;
  /** The administration roles of the mode, from the roles API. */
  roleOptions: readonly AdministrationRole[];
  /** Ids whose mutation is in flight — their per-row controls are disabled. */
  pendingIds: ReadonlySet<string>;
  /** The list failed to load: the message and the way to ask again. */
  error?: DataTableError | undefined;
}

const userId = (user: AdminUserRow): string => user.id;

function rowName(user: AdminUserRow): string {
  return user.name === '' ? user.email : user.name;
}

export const AdminUsersTable = memo(function AdminUsersTable({
  users,
  isLoading,
  selectedIds,
  onSelectionChange,
  sortField,
  sortDirection,
  onSort,
  rowActions,
  roleOptions,
  pendingIds,
  error,
}: AdminUsersTableProps) {
  // View-only mode (R3.4b, issue 2613): the writes are disabled, not hidden.
  const viewOnly = useAdminActionControl(ADMIN_ACTION.usersManage).disabled;

  const sort: GridTableSort | undefined = sortField ? { field: sortField, direction: sortDirection } : undefined;

  const columns: GridTableColumn<AdminUserRow>[] = useMemo(() => {
    const { onSetAdminRoles, onToggleSuspended, onDelete, onOpenActivity, onOpenDevices } = rowActions;
    const definitions: GridTableColumn<AdminUserRow>[] = [
      { field: 'name', label: t('pages.admin.users.column.name', 'Name'), width: 'minmax(8rem, 1fr)', sortable: true },
      {
        field: 'email',
        label: t('pages.admin.users.column.email', 'Email'),
        width: 'minmax(10rem, 1.4fr)',
        sortable: true,
      },
      {
        field: 'last_login',
        label: t('pages.admin.users.column.lastLogin', 'Last login'),
        width: '11rem',
        sortable: true,
        hideBelow: 900,
        render: (user) =>
          user.last_login === null || user.last_login === ''
            ? t('pages.admin.users.neverLoggedIn', 'Never')
            : formatDateTime(user.last_login),
      },
      {
        field: 'suspended',
        label: t('pages.admin.users.column.status', 'Status'),
        width: '7.5rem',
        render: (user) => (
          <StatusChip
            variant="chip"
            tone={user.suspended ? 'warning' : 'success'}
            label={
              user.suspended
                ? t('pages.admin.users.status.suspended', 'Suspended')
                : t('pages.admin.users.status.active', 'Active')
            }
          />
        ),
      },
    ];

    if (onSetAdminRoles) {
      definitions.push({
        field: 'admin_roles',
        label: t('pages.admin.users.column.adminRoles', 'Administration roles'),
        width: 'minmax(13rem, 1.2fr)',
        hideBelow: 760,
        render: (user) => (
          <AdminUserRolesSelect
            held={user.admin_roles}
            roles={roleOptions}
            disabled={viewOnly || pendingIds.has(user.id)}
            onSave={(roleNames) => onSetAdminRoles(user.id, roleNames)}
          />
        ),
      });
    }

    // Unconditional: the suspend and delete controls are permission- and
    // tab-dependent, but the activity control is not, so this column is never
    // empty. User activity is a READ the server authorises on its own.
    definitions.push({
      field: 'actions',
      label: t('pages.admin.users.column.actions', 'Actions'),
      width: '9.5rem',
      align: 'right',
      render: (user) => {
        const busy = viewOnly || pendingIds.has(user.id);
        const actions: RowAction[] = [];
        if (onToggleSuspended) {
          actions.push({
            kind: 'custom',
            label: user.suspended
              ? t('pages.admin.users.action.unsuspend', 'Unsuspend user')
              : t('pages.admin.users.action.suspend', 'Suspend user'),
            icon: user.suspended ? (
              <CheckCircleOutlinedIcon fontSize="small" color="success" />
            ) : (
              <BlockOutlinedIcon fontSize="small" />
            ),
            disabled: busy,
            onClick: () => onToggleSuspended(user),
          });
        }
        actions.push({
          kind: 'custom',
          label: t('pages.admin.users.action.activity', 'User activity'),
          icon: <TimelineOutlinedIcon fontSize="small" />,
          onClick: () => onOpenActivity(user),
        });
        if (onOpenDevices) {
          actions.push({
            kind: 'custom',
            label: t('pages.admin.users.action.devices', 'Devices'),
            icon: <DevicesOutlinedIcon fontSize="small" />,
            'data-testid': `admin-user-devices-${user.id}`,
            onClick: () => onOpenDevices(user),
          });
        }
        if (onDelete) {
          actions.push({ kind: 'delete', disabled: busy, onClick: () => onDelete([user.id]) });
        }
        return <RowActions rowName={rowName(user)} actions={actions} />;
      },
    });

    return definitions;
  }, [rowActions, pendingIds, roleOptions, viewOnly]);

  const selection = useMemo(
    () =>
      onSelectionChange === undefined
        ? undefined
        : {
            selectedKeys: selectedIds,
            onChange: onSelectionChange,
            isSelectable: () => !viewOnly,
            getLabel: (user: AdminUserRow) =>
              t('pages.admin.users.selectRow', 'Select {{name}}', { name: rowName(user) }),
            selectAllLabel: t('pages.admin.users.selectAll', 'Select all users on this page'),
          },
    [onSelectionChange, selectedIds, viewOnly],
  );

  return (
    <DataTable
      label={t('pages.admin.users.tableLabel', 'Users')}
      columns={columns}
      rows={users}
      getRowKey={userId}
      isLoading={isLoading && users.length === 0}
      isFetching={isLoading && users.length > 0}
      error={error}
      emptyMessage={t('pages.admin.users.empty', 'No users')}
      sort={sort}
      onSort={(field) => onSort(field, field === sortField && sortDirection === 'asc' ? 'desc' : 'asc')}
      selection={selection}
      isRowMuted={(user) => user.suspended}
      data-testid="admin-users-table"
    />
  );
});
