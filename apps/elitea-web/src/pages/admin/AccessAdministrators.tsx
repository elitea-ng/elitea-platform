/**
 * Access › Administrators (ADR-0059 decision 6; R3.9b, issue 2615): every
 * person who holds an administration role, once, with every role they hold,
 * and the change of that set through the same assignment control as the
 * Users page (`./AdminUserRolesSelect`).
 *
 * The control lists the roles the server's definitions describe. A role the
 * caller may not give or take from this person is disabled with the
 * server's reason (the subset rule, "not yourself", a role that is never
 * assigned); empty built-in roles (`editor`, `viewer` while they hold
 * nothing) are not listed; custom roles are.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import type { AccessRoleDefinition, AdministrationRoleHolder } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { assignmentRefusals, assignmentRoles, offeredOnAccess } from './accessAssignment';
import { withManagedRefusals } from './accessManaged';
import { AccessManagedRoles } from './AccessManagedRoles';
import { AccessReadState } from './accessRead';
import { AccessRoleSuggestion } from './AccessRoleSuggestion';
import { AdminDangerousActionDialog } from './AdminDangerousActionDialog';
import { adminUiUserId } from './adminUiConfig';
import { AdminUserRolesSelect } from './AdminUserRolesSelect';
import {
  useAccessAdministrators,
  type AccessAdministratorsState,
  type PendingRoleChange,
} from './useAccessAdministrators';

/**
 * The suggestion line is for a holder of an administrator role (issue 2620):
 * it names no access, it only picks which rows show the line.
 */
function holdsAdministratorRole(holder: AdministrationRoleHolder): boolean {
  return holder.roles.some((role) => role.name === 'super_admin' || role.name === 'admin');
}

function holderColumns(
  definitions: readonly AccessRoleDefinition[],
  state: AccessAdministratorsState,
): GridTableColumn<AdministrationRoleHolder>[] {
  return [
    {
      field: 'person',
      label: t('pages.admin.access.holders.person', 'Person'),
      width: 'minmax(12rem, 1fr)',
      render: (holder) => (
        <Box sx={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', minWidth: 0, gap: 0.5 }}>
          <Typography variant="bodyMedium" component="div">
            {holder.name === '' ? holder.email : holder.name}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
            {holder.email}
          </Typography>
          {holder.suspended ? (
            <StatusChip variant="chip" tone="warning" label={t('pages.admin.access.holders.suspended', 'Suspended')} />
          ) : null}
          {holdsAdministratorRole(holder) ? <AccessRoleSuggestion userId={holder.user_id} /> : null}
        </Box>
      ),
    },
    {
      field: 'roles',
      label: t('pages.admin.access.holders.roles', 'Administration roles'),
      width: 'minmax(16rem, 1.4fr)',
      render: (holder) => {
        const isCaller = adminUiUserId() === String(holder.user_id);
        const disabled = state.control.disabled || state.savingUserId === holder.user_id;
        return (
          <Box
            sx={{ display: 'flex', flexDirection: 'column', minWidth: 0, width: '100%' }}
            data-testid={`admin-access-holder-roles-${holder.user_id}`}
          >
            <Tooltip title={state.control.reason ?? ''}>
              <span>
                <AdminUserRolesSelect
                  held={holder.roles.map((role) => role.name)}
                  roles={assignmentRoles(definitions)}
                  offered={offeredOnAccess}
                  refusals={withManagedRefusals(assignmentRefusals(definitions, isCaller), holder)}
                  disabled={disabled}
                  onSave={(roleNames) => state.onRequest(holder, roleNames)}
                />
              </span>
            </Tooltip>
            <AccessManagedRoles
              holder={holder}
              disabled={disabled}
              onGrantDirectly={(role) => state.onRequestDirect(holder, role.name)}
            />
          </Box>
        );
      },
    },
  ];
}

const holderKey = (holder: AdministrationRoleHolder): string => holder.user_id;

function HoldersTable({ state }: { readonly state: AccessAdministratorsState }): ReactNode {
  const { holders, definitions } = state;
  if (holders === undefined || definitions === undefined) return null;
  return (
    <DataTable
      label={t('pages.admin.access.holders.label', 'Administrators')}
      columns={holderColumns(definitions, state)}
      rows={holders}
      getRowKey={holderKey}
      getRowTestId={(holder) => `admin-access-holder-${holder.user_id}`}
      emptyMessage={t('pages.admin.access.holders.empty', 'Nobody holds an administration role.')}
      data-testid="admin-access-holders-table"
    />
  );
}

function changeDialog(pending: PendingRoleChange) {
  if (pending.directRole !== undefined) {
    return {
      action: 'POST /api/v2/console/auth_users/{mode} set_admin_role' as const,
      title: t('pages.admin.access.managed.dialogTitle', 'Grant a group role directly'),
      change: t(
        'pages.admin.access.managed.dialogChange',
        'The person keeps the role {{role}} when they leave the identity provider group: it gets a direct grant beside the group. Their other roles do not change.',
        { role: pending.directRole },
      ),
      target: pending.holder.email,
      confirmLabel: t('pages.admin.access.managed.dialogConfirm', 'Grant directly'),
    };
  }
  return {
    action: 'POST /api/v2/console/auth_users/{mode} set_admin_role' as const,
    title: t('pages.admin.users.dangerous.rolesTitle', 'Change administration roles'),
    change: t(
      'pages.admin.users.dangerous.rolesChange',
      'The person holds exactly these administration roles afterwards: {{roles}}.',
      { roles: pending.roleNames.length === 0 ? '—' : pending.roleNames.join(', ') },
    ),
    target: pending.holder.email,
    confirmLabel: t('pages.admin.users.dangerous.rolesConfirm', 'Change roles'),
  };
}

export function AccessAdministrators(): ReactNode {
  const state = useAccessAdministrators();
  const loading = state.holders === undefined || state.definitions === undefined;
  return (
    <>
      {state.error === '' ? null : (
        <Alert severity="error" onClose={state.onDismissError} data-testid="admin-access-holders-failure">
          {state.error}
        </Alert>
      )}
      {loading ? (
        <AccessReadState tab="holders" pending={state.reading && state.readError === null} error={state.readError} />
      ) : (
        <HoldersTable state={state} />
      )}
      {state.pending === undefined ? null : (
        <AdminDangerousActionDialog
          open
          {...changeDialog(state.pending)}
          reach={{ count: 1, unit: 'people' }}
          pending={false}
          onClose={state.onCancel}
          onConfirm={state.onConfirm}
        />
      )}
    </>
  );
}
