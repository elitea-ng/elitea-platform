/**
 * The custom roles that still hold a legacy permission (ADR-0059 decision 2,
 * "Until then"; R4.5, issue 2551): `runtime.plugins` and
 * `configuration.governance` end on the sunset date, when a migration
 * replaces them in every role. Each role is shown with the narrow set the
 * server's registry proposes, and with a Replace control that takes the set
 * early, as one critical matrix edit confirmed in the dangerous-action
 * dialog.
 *
 * Shown on the Access page and under the posture check that names these
 * roles. The server decides everything: the list, the set, and whether the
 * caller may replace (it holds every permission involved, and the role is
 * not the caller's own unless the caller is a global administrator).
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { useListLegacyPermissionRoles } from '@/shared/api/generated/admin/admin';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { LegacyPermissionRole } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { useReplaceLegacyPermissions } from './api/adminAccessReportsApi';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminActionControl, useAdminWritable } from './adminWriteAccess';
import { useAdminDangerousConfirm } from './useAdminDangerousConfirm';

/** The permission of the matrix edit, which the server's gate asks for. */
const MATRIX_EDIT = 'configuration.roles.permissions.edit';

/** The action table key of the replacement. */
const REPLACE_ACTION = 'POST /api/v2/admin/access/legacy_permissions/{role}/replace' as const;

function Names({ names, testId }: { readonly names: readonly string[]; readonly testId: string }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }} data-testid={testId}>
      {names.map((name) => (
        <Chip key={name} size="small" variant="outlined" label={name} />
      ))}
    </Box>
  );
}

interface RoleCardProps {
  readonly role: LegacyPermissionRole;
  readonly onReplace: (role: LegacyPermissionRole) => void;
  readonly pending: boolean;
}

function RoleCard({ role, onReplace, pending }: RoleCardProps): ReactNode {
  const control = useAdminActionControl(MATRIX_EDIT);
  const button = (
    <span>
      <Button
        size="small"
        variant="elitea"
        color="primary"
        disabled={control.disabled || pending}
        onClick={() => onReplace(role)}
        sx={{ textTransform: 'none' }}
        data-testid={`admin-access-legacy-replace-${role.name}`}
      >
        {t('pages.admin.access.legacy.replace', 'Replace now')}
      </Button>
    </span>
  );
  return (
    <Box
      component="li"
      sx={{ display: 'flex', flexDirection: 'column', gap: 1, py: 1 }}
      data-testid={`admin-access-legacy-role-${role.name}`}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1 }}>
        <Typography variant="bodyMedium" component="div">
          {role.name}
        </Typography>
        {control.reason === undefined ? button : <Tooltip title={control.reason}>{button}</Tooltip>}
      </Box>
      <Typography variant="bodySmall" component="div" color="role.text">
        {t('pages.admin.access.legacy.holds', 'Holds the legacy permissions')}
      </Typography>
      <Names names={role.legacy} testId={`admin-access-legacy-held-${role.name}`} />
      <Typography variant="bodySmall" component="div" color="role.text">
        {t('pages.admin.access.legacy.proposed', 'Replaced by these narrow permissions')}
      </Typography>
      <Names names={role.proposed} testId={`admin-access-legacy-proposed-${role.name}`} />
    </Box>
  );
}

function refusalMessage(error: unknown): string {
  if (error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 403) {
    return t(
      'pages.admin.access.legacy.refused',
      'The replacement was refused: you must hold every permission it removes or adds, and you cannot change a role you hold.',
    );
  }
  return t('pages.admin.access.legacy.failed', 'The replacement failed. Read the list again and retry.');
}

function useLegacyReplace(): {
  readonly ask: (role: LegacyPermissionRole) => void;
  readonly dialog: ReactNode;
  readonly pending: boolean;
  readonly error: string | undefined;
} {
  // The read-only wrapper of the Access item: at `read` nothing is sent.
  const access = useAdminWritable(ADMIN_ITEM.access);
  const replace = access.guard(useReplaceLegacyPermissions());
  const confirm = useAdminDangerousConfirm();
  const [error, setError] = useState<string | undefined>(undefined);
  const ask = (role: LegacyPermissionRole): void => {
    setError(undefined);
    confirm.ask({
      action: REPLACE_ACTION,
      title: t('pages.admin.access.legacy.confirmTitle', 'Replace the legacy permissions of {{role}}', { role: role.name }),
      change: t(
        'pages.admin.access.legacy.confirmChange',
        'Removes {{legacy}} from the role and adds {{count}} narrow permissions. Pages that a narrow permission gates stay open; a place that still names only the legacy name closes, so check the role afterwards.',
        { legacy: role.legacy.join(', '), count: role.add.length },
      ),
      reach: { count: undefined, unit: 'people' },
      target: role.name,
      confirmLabel: t('pages.admin.access.legacy.replace', 'Replace now'),
      run: (reason) => {
        replace.mutate({ role: role.name, reason }, { onError: (failure) => setError(refusalMessage(failure)) });
      },
    });
  };
  return { ask, dialog: confirm.dialog, pending: replace.isPending, error };
}

export function AccessLegacyPermissions(): ReactNode {
  const query = useListLegacyPermissionRoles({
    query: { select: (response) => (response.status === 200 ? response.data.roles : undefined) },
  });
  const replace = useLegacyReplace();
  if (query.isPending) return null;
  if (query.data === undefined) {
    return (
      <Alert severity="warning" data-testid="admin-access-legacy-error">
        {t('pages.admin.access.legacy.error', 'The custom roles with a legacy permission could not be read.')}
      </Alert>
    );
  }
  if (query.data.length === 0) return null;
  return (
    <Box component="section" sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="admin-access-legacy">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.access.legacy.title', 'Custom roles with a legacy permission')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {t(
          'pages.admin.access.legacy.subtitle',
          'runtime.plugins and configuration.governance end on the sunset date, when a migration replaces them with these narrow sets. Replace them now to see the result before that day.',
        )}
      </Typography>
      {replace.error === undefined ? null : (
        <Alert severity="error" data-testid="admin-access-legacy-replace-error">
          {replace.error}
        </Alert>
      )}
      <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }}>
        {query.data.map((role) => (
          <RoleCard key={role.name} role={role} onReplace={replace.ask} pending={replace.pending} />
        ))}
      </Box>
      {replace.dialog}
    </Box>
  );
}
