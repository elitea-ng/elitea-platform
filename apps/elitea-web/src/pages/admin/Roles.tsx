/**
 * Admin › Access › Matrix — the platform permission matrix (unit A14, issue
 * 200; the Matrix tab of Access since ADR-0059 R3.9b, issue 2615).
 *
 * Reference (read-only): `frontends/admin_ui/frontend/src/pages/RolesPage/`.
 * Rewritten against this app's stack: Redux Toolkit → TanStack Query
 * (`./api/adminRolesApi`), axios → `eliteaFetch`, react-router → TanStack Router
 * (`./router`), MUI 7 → 9. State and handlers live in `./useAdminRolesPage`.
 *
 * ## What is real and what is not
 *
 * All four tabs and all three writes are REAL. Two of the endpoints
 * (`PUT`, `POST`) had no route at all before this unit, and the `GET` ignored
 * its `{scope}` segment so the Public and Support tabs were rendering the
 * central administration matrix; `internal/api/v2/admin/roles.go` implements all
 * of them for real, covered by write-then-re-read tests.
 *
 * Role DEFINITIONS — create, rename, delete — arrived later (gap G9) and are
 * real too: `POST | PUT | DELETE /admin/roles/{scope}/{mode}`, gated on
 * `configuration.roles.roles.{create,edit,delete}` and granted by
 * migrations/shared/0111. Before them the matrix could edit the CELLS of a
 * table whose columns already existed and nothing could change the columns, so
 * a deployment that wanted a `security_reviewer` role had to INSERT it by hand.
 * Dialogs live in `./AdminRoleDialogs`.
 *
 * A created STANDARD role reaches projects that already exist through the
 * "Apply to Projects" button beside it, which is the control that already
 * pushed the standard matrix out. No second control was invented for it.
 *
 * The one thing that can be unavailable is the SUPPORT tab, and only when the
 * deployment has not configured a support project (`SUPPORT_PROJECT_ID`). That
 * is the legacy behaviour too — its handler 404s with the same meaning — and it
 * is rendered as the server's own sentence rather than as "Failed to load", so
 * the operator is told what to set.
 *
 * ## Authorisation
 *
 * `window.admin_ui_config.permissions` is presentation state and never a gate —
 * see `./adminUiConfig`. Both writes are gated server-side on
 * `configuration.roles.permissions.edit` and the read on `…view`, resolved from
 * `auth_core__user_role` per request.
 *
 * One deliberate difference from the reference: it disabled the `super_admin`
 * COLUMN for anyone who was not a super admin. No server rule has ever backed
 * that — neither the legacy `permissions.py` nor `roles.go` treats
 * `super_admin` specially here — so reproducing it would be presentation posing
 * as authorisation, the inversion #11 got wrong in the gateway. The column a
 * SERVER actually refuses, `system`, is the one rendered disabled.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';
import Typography from '@mui/material/Typography';

import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';
import { t } from '@/shared/i18n';

import { AdminDangerousActionDialog } from './AdminDangerousActionDialog';
import { RoleNameDialog } from './AdminRoleDialogs';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ACTION_PERMISSION, ADMIN_ITEM } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';
import { PermissionMatrix } from './PermissionMatrix';
import { useAdminRolesPage, type AdminRolesPageState } from './useAdminRolesPage';


function savedText(message: string): string {
  if (message === 'synced') {
    return t('pages.admin.roles.saved.synced', 'Permissions synced to shared projects.');
  }
  if (message === 'roleCreated') {
    return t(
      'pages.admin.roles.saved.roleCreated',
      'Role created. Grant its permissions below, then use Apply to Projects to push a standard role to existing projects.',
    );
  }
  if (message === 'roleRenamed') return t('pages.admin.roles.saved.roleRenamed', 'Role renamed.');
  if (message === 'roleDeleted') return t('pages.admin.roles.saved.roleDeleted', 'Role deleted.');
  return t('pages.admin.roles.saved.matrix', 'Permissions saved.');
}

function errorText(message: string): string {
  if (message === 'save') return t('pages.admin.roles.error.save', 'Failed to save permissions.');
  if (message === 'sync') {
    return t('pages.admin.roles.error.sync', 'Failed to sync permissions to projects.');
  }
  return message;
}

/**
 * The dialogs' own fallback sentences. A refusal from the SERVER is shown
 * verbatim instead of these: a 409 names the role and, for a delete, how many
 * members still hold it, and that count is the fact the operator acts on.
 */
function roleWriteText(message: string | undefined): string | undefined {
  if (message === undefined) return undefined;
  if (message === 'roleCreate') {
    return t('pages.admin.roles.error.roleCreate', 'Failed to create the role.');
  }
  if (message === 'roleRename') {
    return t('pages.admin.roles.error.roleRename', 'Failed to rename the role.');
  }
  if (message === 'roleDelete') {
    return t('pages.admin.roles.error.roleDelete', 'Failed to delete the role.');
  }
  return message;
}

/**
 * A header action keeps its label on one line and does not give up width:
 * the search field beside it shrinks first. Without this the 28px pill
 * stacked "New role" on two lines.
 */
const headerActionSx = { whiteSpace: 'nowrap', flexShrink: 0 } as const;

function RolesActions({ state }: { readonly state: AdminRolesPageState }) {
  const createControl = useAdminActionControl(ADMIN_ACTION_PERMISSION.roleCreate);
  const applyControl = useAdminActionControl(ADMIN_ACTION_PERMISSION.rolePermissionsEdit);
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
      {state.isDirty ? null : (
        <Button
          variant="secondary"
          size="small"
          sx={headerActionSx}
          disabled={state.isWritingRole || state.isSaving || createControl.disabled}
          title={createControl.reason}
          onClick={state.onCreateRole}
          data-testid="admin-roles-new-role"
        >
          {t('pages.admin.roles.action.newRole', 'New role')}
        </Button>
      )}
      {state.onApplyToProjects && !state.isDirty ? (
        <Button
          variant="elitea" color="primary"
          size="small"
          sx={headerActionSx}
          disabled={state.isSyncing || state.isSaving || applyControl.disabled}
          title={applyControl.reason}
          onClick={state.onApplyToProjects}
          data-testid="admin-roles-apply"
        >
          {t('pages.admin.roles.action.applyToProjects', 'Apply to Projects')}
        </Button>
      ) : null}
      {state.canEdit && state.isDirty ? (
        <>
          <Button variant="secondary" size="small" sx={headerActionSx} disabled={state.isSaving} onClick={state.onDiscard}>
            {t('pages.admin.roles.action.discard', 'Discard')}
          </Button>
          <Button variant="elitea" color="primary" size="small" sx={headerActionSx} disabled={state.isSaving} onClick={state.onSave}>
            {t('pages.admin.roles.action.save', 'Save')}
          </Button>
        </>
      ) : null}
    </Box>
  );
}

function RolesBody({ state }: { readonly state: AdminRolesPageState }) {
  if (state.isError) {
    return (
      <Alert severity="warning" data-testid="admin-roles-unavailable">
        {state.unavailableReason ??
          t('pages.admin.roles.error.load', 'Failed to load the permission matrix.')}
      </Alert>
    );
  }
  if (!state.rows) {
    return (
      <Typography variant="bodyMedium" color="text.secondary">
        {t('pages.admin.roles.loading', 'Loading permissions…')}
      </Typography>
    );
  }
  return (
    <PermissionMatrix
      rows={state.rows}
      roles={state.roles}
      deprecated={state.deprecated}
      search={state.search}
      readOnly={!state.canEdit}
      lockedRoles={state.lockedRoles}
      onChange={state.onChange}
      renameHandlerFor={state.renameHandlerFor}
      deleteHandlerFor={state.deleteHandlerFor}
    />
  );
}

/**
 * The matrix under the read-only wrapper (R3.4b, issue 2613). Since R3.9b
 * (issue 2615) it is the Matrix tab of Access, and `/roles` opens that tab.
 */
export function AdminRoles() {
  return (
    <AdminWritable itemId={ADMIN_ITEM.access}>
      <RolesPage />
    </AdminWritable>
  );
}

function RolesPage() {
  const state = useAdminRolesPage();

  return (
    <Box
      sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem', flex: 1, minHeight: 0 }}
      data-testid="admin-roles-matrix"
    >
      <Box
        sx={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          gap: '1rem',
          flexWrap: 'wrap',
        }}
      >
        <Typography variant="headingMedium" component="h2">
          {t('pages.admin.access.matrix', 'Permission matrix')}
        </Typography>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
          <SimpleSearchBar
            value={state.search}
            onChange={state.onSearchChange}
            placeholder={t('pages.admin.roles.search', 'Search permissions')}
            data-testid="admin-roles-search"
          />
          <RolesActions state={state} />
        </Box>
      </Box>

      <AdminViewOnlyNotice />

      <Tabs value={state.activeTab} onChange={state.onTabChange} sx={{ minHeight: '2.5rem' }}>
        <Tab
          label={t('pages.admin.roles.tab.admin', 'Admin Roles')}
          sx={{ textTransform: 'none', minHeight: '2.5rem' }}
        />
        <Tab
          label={t('pages.admin.roles.tab.standard', 'Standard Roles')}
          sx={{ textTransform: 'none', minHeight: '2.5rem' }}
        />
        <Tab
          label={t('pages.admin.roles.tab.public', 'Public Project')}
          sx={{ textTransform: 'none', minHeight: '2.5rem' }}
        />
        <Tab
          label={t('pages.admin.roles.tab.support', 'Support Project')}
          sx={{ textTransform: 'none', minHeight: '2.5rem' }}
        />
      </Tabs>

      <Box sx={{ height: '0.25rem' }}>{state.isFetching ? <LinearProgress /> : null}</Box>

      {state.errorMessage ? (
        <Alert severity="error" onClose={state.onDismissError}>
          {errorText(state.errorMessage)}
        </Alert>
      ) : null}
      {state.savedMessage ? (
        <Alert severity="success" onClose={state.onDismissSaved}>
          {savedText(state.savedMessage)}
        </Alert>
      ) : null}

      <Box sx={{ display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0 }}>
        <RolesBody state={state} />
      </Box>

      <RoleNameDialog
        open={state.roleDialog !== null}
        mode={state.roleDialog?.mode ?? 'create'}
        role={state.roleDialog?.role ?? ''}
        existingRoles={state.roles}
        isSubmitting={state.isWritingRole}
        failureReason={roleWriteText(state.roleWriteFailure)}
        onClose={state.onCloseRoleDialog}
        onSubmit={state.onSubmitRoleDialog}
      />
      {state.roleToDelete !== null ? (
        <AdminDangerousActionDialog
          open
          action="DELETE /api/v2/admin/roles/{scope}/{mode}"
          title={t('pages.admin.roles.delete.title', 'Delete role')}
          change={t(
            'pages.admin.roles.delete.warningBody',
            'Every permission granted to this role goes with it. A role that is still assigned to anyone is refused, and the response says how many assignments remain.',
          )}
          reach={{ count: undefined, unit: 'people' }}
          target={state.roleToDelete}
          confirmLabel={t('pages.admin.roles.delete.submit', 'Delete role')}
          pending={state.isWritingRole}
          error={roleWriteText(state.roleWriteFailure)}
          onClose={state.onCloseRoleDialog}
          onConfirm={state.onConfirmDeleteRole}
        />
      ) : null}
      {state.confirmDialog}
    </Box>
  );
}
