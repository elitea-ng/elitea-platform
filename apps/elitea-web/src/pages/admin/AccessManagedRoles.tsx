/**
 * The roles a SCIM group gives one administrator (ADR-0059 R4.4b, issue
 * 2622), under the assignment control of the Administrators tab.
 *
 * Each line names the role, its group and binding, and whether the role also
 * has a direct grant. Without one, "Grant directly" asks for a direct grant
 * of the role (`set_admin_role` with `direct_role_names`), through the
 * dangerous-action dialog of a role change: after it, the role stays when the
 * person leaves the group. The page offers no removal: the identity provider
 * decides a role a group gives.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import type { AdministrationRoleHolder, AdministrationRoleHolderRole } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';

import { bindingNames, managedRolesOf } from './accessManaged';
import { adminRoleLabel } from './adminRoleCopy';

export interface AccessManagedRolesProps {
  readonly holder: AdministrationRoleHolder;
  /** A role change is not allowed (view only, no permission, a change in flight). */
  readonly disabled: boolean;
  readonly onGrantDirectly: (role: AdministrationRoleHolderRole) => void;
}

export function AccessManagedRoles({ holder, disabled, onGrantDirectly }: AccessManagedRolesProps): ReactNode {
  const managed = managedRolesOf(holder);
  if (managed.length === 0) return null;
  return (
    <Box sx={{ marginTop: 1, display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      {managed.map((role) => (
        <Box
          key={role.name}
          sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}
          data-testid={`admin-access-managed-${String(holder.user_id)}-${role.name}`}
        >
          <Typography variant="bodySmall" color="role.text">
            <ShortIds text={t('pages.admin.access.managed.line', '{{role}}: managed by the group {{groups}}.', {
              role: adminRoleLabel(role.name),
              groups: bindingNames(role),
            })} />
            {role.also_direct
              ? ` ${t('pages.admin.access.managed.alsoDirect', 'Also granted directly: it stays when the person leaves the group.')}`
              : ''}
          </Typography>
          {role.also_direct ? null : (
            <Button
              size="small"
              variant="text"
              disabled={disabled}
              onClick={() => onGrantDirectly(role)}
              data-testid={`admin-access-grant-directly-${String(holder.user_id)}-${role.name}`}
            >
              {t('pages.admin.access.managed.grantDirectly', 'Grant directly')}
            </Button>
          )}
        </Box>
      ))}
    </Box>
  );
}
