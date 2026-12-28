/**
 * Access › Roles (ADR-0059 decision 6 and decision 8; R3.9a and R3.9c,
 * issues 2540 and 2616): what each administration role can do, read from
 * `GET /console/access/role-definitions`: the console items its set opens, each
 * at read or write, its seed status (built-in, kept as found, never
 * assigned, custom) and whether its set is locked, its permission count, and
 * whether the caller may give it to another person. All of it is the
 * server's answer; the page re-implements no role rule.
 */
import type { ReactNode } from 'react';

import LockOutlinedIcon from '@mui/icons-material/LockOutlined';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Typography from '@mui/material/Typography';

import { useGetAccessRoleDefinitions } from '@/shared/api/generated/admin/admin';
import type { AccessRoleDefinition } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, formatNumber, type GridTableColumn } from '@/shared/ui/grid-table';

import { consoleItemLabel, refusalLabel, roleStatusLabel } from './accessCopy';
import { AccessReadState } from './accessRead';
import { adminRoleLabel } from './adminRoleCopy';

/** A role's name as the console shows it. */
export function definitionLabel(role: AccessRoleDefinition): string {
  return adminRoleLabel(role.name, {
    name: role.name,
    builtIn: role.built_in,
    marker: null,
    displayName: role.display_name,
    holdsPermissions: role.permission_count > 0,
  });
}

/** One console item at a level, as a chip. */
export function itemLevelLabel(itemId: string, level: string): string {
  return level === 'write'
    ? t('pages.admin.access.levelWrite', '{{item}}: change', { item: consoleItemLabel(itemId) })
    : t('pages.admin.access.levelRead', '{{item}}: view', { item: consoleItemLabel(itemId) });
}

function RoleOpens({ role }: { readonly role: AccessRoleDefinition }): ReactNode {
  if (role.areas.length === 0) {
    return (
      <Typography variant="bodySmall" color="role.text">
        {t('pages.admin.access.opensNothing', 'Opens nothing in the console')}
      </Typography>
    );
  }
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
      {role.areas.flatMap((area) =>
        area.items.map((entry) => (
          <Chip
            key={entry.id}
            size="small"
            variant={entry.level === 'write' ? 'filled' : 'outlined'}
            label={itemLevelLabel(entry.id, entry.level)}
            data-testid={`admin-access-item-${role.name}-${entry.id}`}
            data-level={entry.level}
          />
        )),
      )}
    </Box>
  );
}

function RoleKind({ role }: { readonly role: AccessRoleDefinition }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: 0.5 }}>
      <span>{roleStatusLabel(role.status)}</span>
      {role.locked ? (
        <Chip
          size="small"
          variant="outlined"
          icon={<LockOutlinedIcon fontSize="inherit" />}
          label={t('pages.admin.access.locked', 'Locked')}
          data-testid={`admin-access-locked-${role.name}`}
        />
      ) : null}
    </Box>
  );
}

function roleColumns(): GridTableColumn<AccessRoleDefinition>[] {
  return [
    {
      field: 'role',
      label: t('pages.admin.access.table.role', 'Role'),
      width: 'minmax(10rem, 1fr)',
      render: (role) => (
        <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
          {/* Block elements: these variants render as inline spans in this theme. */}
          <Typography variant="bodyMedium" component="div">
            {definitionLabel(role)}
          </Typography>
          {role.held_by_caller ? (
            <Typography
              variant="bodySmall"
              component="div"
              sx={{ color: 'role.textMuted' }}
              data-testid="admin-access-yours"
            >
              {t('pages.admin.access.yours', 'You hold this role')}
            </Typography>
          ) : null}
        </Box>
      ),
    },
    {
      field: 'status',
      label: t('pages.admin.access.table.status', 'Kind'),
      width: 'minmax(8rem, 0.8fr)',
      render: (role) => (
        <Box data-testid={`admin-access-status-${role.name}`} data-status={role.status}>
          <RoleKind role={role} />
        </Box>
      ),
    },
    {
      field: 'permissions',
      label: t('pages.admin.access.table.permissions', 'Permissions'),
      width: '8rem',
      align: 'right',
      hideBelow: 700,
      render: (role) => formatNumber(role.permission_count),
    },
    {
      field: 'opens',
      label: t('pages.admin.access.table.opens', 'What it opens'),
      width: 'minmax(14rem, 2.5fr)',
      hideBelow: 900,
      render: (role) => <RoleOpens role={role} />,
    },
    {
      field: 'assign',
      label: t('pages.admin.access.table.assign', 'Assignment'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 760,
      render: (role) => (
        <span data-testid={`admin-access-assignable-${role.name}`} data-assignable={role.assignable_by_caller}>
          {role.assignable_by_caller
            ? t('pages.admin.access.assignable', 'You can assign it')
            : refusalLabel(role.refusal_code)}
        </span>
      ),
    },
  ];
}

const roleKey = (role: AccessRoleDefinition): string => role.name;

function RolesTable({ roles }: { readonly roles: readonly AccessRoleDefinition[] }): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.access.table.label', 'Administration roles')}
      columns={roleColumns()}
      rows={roles}
      getRowKey={roleKey}
      getRowTestId={(role) => `admin-access-role-${role.name}`}
      data-testid="admin-access-roles-table"
    />
  );
}

export function AccessRoles(): ReactNode {
  const query = useGetAccessRoleDefinitions({
    query: { select: (response) => (response.status === 200 ? response.data.roles : undefined) },
  });
  if (query.data === undefined) {
    return <AccessReadState tab="definitions" pending={query.isPending} error={query.error} />;
  }
  return <RolesTable roles={query.data} />;
}
