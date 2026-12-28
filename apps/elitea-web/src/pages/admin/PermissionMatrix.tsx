/**
 * The permission matrix of the admin Roles page (unit A14).
 *
 * Reference (read-only):
 * `frontends/admin_ui/frontend/src/pages/RolesPage/PermissionMatrix.jsx`.
 * Same behaviour — permissions grouped by their first two dotted segments,
 * groups collapsed by default and auto-expanded by a search, a tri-state group
 * checkbox per role — rewritten as a real table (see `./PermissionMatrixRows`).
 *
 * Edits are reported UP as a row transform, never applied here: the draft lives
 * in `useAdminRolesPage`, which is also what decides whether it is dirty.
 *
 * The expansion state is stored WITH the search it belongs to rather than being
 * re-seeded by an effect. The reference's effect re-expanded every match on any
 * render while a search was active, so collapsing a group during a search did
 * nothing at all — a control that silently no-ops.
 */
import { Fragment, memo, useCallback, useMemo, useState } from 'react';

import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import LockOutlinedIcon from '@mui/icons-material/LockOutlined';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { useScrollAccess } from '@/shared/ui/lib/useScrollAccess';
import { plainTableSx } from '@/shared/ui/grid-table';

import type { PermissionMatrixRow } from './api/adminRolesApi';
import { PermissionCellRow, PermissionGroupRow, humaniseRole } from './PermissionMatrixRows';
import { ADMIN_ACTION } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';
import { isLockedGrant, type DeprecatedGrants } from './deprecatedGrants';

export interface PermissionMatrixProps {
  readonly rows: readonly PermissionMatrixRow[];
  readonly roles: readonly string[];
  /** The permission names to mark deprecated, with their holders (ADR-0059 R0.14a). */
  readonly deprecated?: DeprecatedGrants;
  readonly search: string;
  readonly readOnly: boolean;
  /** Role columns whose set is locked: shown as locked, never editable (ADR-0059 R0.7). */
  readonly lockedRoles?: ReadonlySet<string> | undefined;
  readonly onChange: (updater: (rows: readonly PermissionMatrixRow[]) => PermissionMatrixRow[]) => void;
  /**
   * Role DEFINITION controls, per column (gap G9). Returning `undefined` for a
   * role means the control is not offered for it — a built-in role, or an
   * operator who is not shown the permission. The server refuses either way;
   * these two exist so a control does not appear to work and then 409.
   */
  readonly renameHandlerFor?: (role: string) => (() => void) | undefined;
  readonly deleteHandlerFor?: (role: string) => (() => void) | undefined;
}

type PermissionGroup = readonly [string, PermissionMatrixRow[]];

/** Expansion, remembered against the search term it was chosen under. */
interface ExpansionState {
  readonly search: string;
  readonly groups: ReadonlySet<string>;
}

/** `models.admin.audit_trail.view` → `models.admin`. */
function groupKeyOf(permission: string): string {
  const parts = permission.split('.');
  return parts.length >= 2 ? `${parts[0]}.${parts[1]}` : permission;
}

function groupRows(rows: readonly PermissionMatrixRow[], search: string): PermissionGroup[] {
  const needle = search.trim().toLowerCase();
  const groups = new Map<string, PermissionMatrixRow[]>();
  for (const row of rows) {
    if (needle && !row.name.toLowerCase().includes(needle)) continue;
    const key = groupKeyOf(row.name);
    const bucket = groups.get(key);
    if (bucket) bucket.push(row);
    else groups.set(key, [row]);
  }
  return [...groups.entries()].sort(([a], [b]) => a.localeCompare(b));
}

/**
 * A NEW search expands every group it matched; anything else keeps whatever the
 * operator last chose. Clearing the search keeps it too, so the groups they were
 * reading do not slam shut.
 */
function resolveExpanded(
  state: ExpansionState,
  search: string,
  grouped: readonly PermissionGroup[],
): ReadonlySet<string> {
  if (state.search === search || search.trim() === '') return state.groups;
  return new Set(grouped.map(([groupName]) => groupName));
}

export const PermissionMatrix = memo(function PermissionMatrix({
  rows,
  roles,
  deprecated,
  search,
  readOnly,
  lockedRoles,
  onChange,
  renameHandlerFor,
  deleteHandlerFor,
}: PermissionMatrixProps) {
  const scroll = useScrollAccess(t('pages.admin.roles.table', 'Permission matrix'), true);
  const [expansion, setExpansion] = useState<ExpansionState>({ search: '', groups: new Set() });
  const renameControl = useAdminActionControl(ADMIN_ACTION.roleRename);
  const deleteControl = useAdminActionControl(ADMIN_ACTION.roleDelete);

  const grouped = useMemo(() => groupRows(rows, search), [rows, search]);
  const expanded = useMemo(() => resolveExpanded(expansion, search, grouped), [expansion, search, grouped]);

  const onToggleExpand = useCallback(
    (groupName: string) => {
      const next = new Set(expanded);
      if (next.has(groupName)) next.delete(groupName);
      else next.add(groupName);
      setExpansion({ search, groups: next });
    },
    [expanded, search],
  );

  const onToggle = useCallback(
    (permissionName: string, role: string, value: boolean) => {
      onChange((current) => current.map((row) => (row.name === permissionName ? { ...row, [role]: value } : row)));
    },
    [onChange],
  );

  // A group toggle skips a deprecated cell the role does not hold: the save
  // would be refused with permission_deprecated.
  const onToggleGroupRole = useCallback(
    (groupName: string, role: string, value: boolean) => {
      onChange((current) =>
        current.map((row) =>
          groupKeyOf(row.name) === groupName && !isLockedGrant(deprecated, row.name, role)
            ? { ...row, [role]: value }
            : row,
        ),
      );
    },
    [onChange, deprecated],
  );

  const expandAll = useCallback(
    () => setExpansion({ search, groups: new Set(grouped.map(([groupName]) => groupName)) }),
    [grouped, search],
  );
  const collapseAll = useCallback(() => setExpansion({ search, groups: new Set() }), [search]);

  if (grouped.length === 0) {
    return (
      <Box sx={{ padding: '2rem', textAlign: 'center' }}>
        <Typography variant="bodyMedium" color="text.secondary">
          {t('pages.admin.roles.empty', 'No permissions match the search.')}
        </Typography>
      </Box>
    );
  }

  return (
    <TableContainer ref={scroll.ref} {...scroll.props} sx={{ flex: 1, minHeight: 0, overflowX: 'auto' }}>
      <Table sx={plainTableSx} size="small" stickyHeader aria-label={t('pages.admin.roles.table', 'Permission matrix')}>
        <TableHead>
          <TableRow>
            <TableCell>
              <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                <Typography variant="labelMedium">{t('pages.admin.roles.column.permission', 'Permission')}</Typography>
                <Button size="small" variant="text" onClick={expandAll}>
                  {t('pages.admin.roles.action.expandAll', 'Expand all')}
                </Button>
                <Button size="small" variant="text" onClick={collapseAll}>
                  {t('pages.admin.roles.action.collapseAll', 'Collapse all')}
                </Button>
              </Box>
            </TableCell>
            {roles.map((role) => {
              const onRename = renameHandlerFor?.(role);
              const onDelete = deleteHandlerFor?.(role);
              return (
                <TableCell key={role} align="center">
                  <Box
                    sx={{
                      display: 'flex',
                      flexDirection: 'column',
                      alignItems: 'center',
                      gap: '0.125rem',
                    }}
                  >
                    <Typography variant="labelMedium" sx={{ textTransform: 'capitalize' }}>
                      {humaniseRole(role)}
                    </Typography>
                    {lockedRoles?.has(role) ? (
                      <Chip
                        size="small"
                        variant="outlined"
                        icon={<LockOutlinedIcon fontSize="inherit" />}
                        label={t('pages.admin.roles.locked', 'Locked')}
                        title={t(
                          'pages.admin.roles.lockedHint',
                          'A built-in role: its permissions are set by the platform and cannot be changed here.',
                        )}
                        data-testid={`admin-roles-locked-${role}`}
                      />
                    ) : null}
                    {onRename || onDelete ? (
                      <Box sx={{ display: 'flex', gap: '0.125rem' }}>
                        {onRename ? (
                          <IconButton
                            size="small"
                            aria-label={t('pages.admin.roles.action.renameRole', 'Rename role: {{role}}', {
                              role,
                            })}
                            disabled={renameControl.disabled}
                            title={renameControl.reason}
                            onClick={onRename}
                          >
                            <EditOutlinedIcon fontSize="inherit" />
                          </IconButton>
                        ) : null}
                        {onDelete ? (
                          <IconButton
                            size="small"
                            aria-label={t('pages.admin.roles.action.deleteRole', 'Delete role: {{role}}', {
                              role,
                            })}
                            disabled={deleteControl.disabled}
                            title={deleteControl.reason}
                            onClick={onDelete}
                          >
                            <DeleteOutlinedIcon fontSize="inherit" />
                          </IconButton>
                        ) : null}
                      </Box>
                    ) : null}
                  </Box>
                </TableCell>
              );
            })}
          </TableRow>
        </TableHead>
        <TableBody>
          {grouped.map(([groupName, permissions]) => (
            <Fragment key={groupName}>
              <PermissionGroupRow
                groupName={groupName}
                permissions={permissions}
                roles={roles}
                expanded={expanded.has(groupName)}
                onToggleExpand={onToggleExpand}
                onToggleGroupRole={onToggleGroupRole}
                deprecated={deprecated}
                readOnly={readOnly}
                lockedRoles={lockedRoles}
              />
              {expanded.has(groupName)
                ? permissions.map((permission) => (
                    <PermissionCellRow
                      key={permission.name}
                      permission={permission}
                      roles={roles}
                      deprecatedHolders={deprecated?.get(permission.name)}
                      onToggle={onToggle}
                      readOnly={readOnly}
                      lockedRoles={lockedRoles}
                    />
                  ))
                : null}
            </Fragment>
          ))}
        </TableBody>
      </Table>
    </TableContainer>
  );
});
