/**
 * Which narrow role would cover an administrator's recent actions (ADR-0059
 * R3.16, issue 2620), one line on the Administrators tab of Access for a
 * holder of `admin` or `super_admin`.
 *
 * The server answers it (`GET /admin/access/roles/{user_id}/suggestion`)
 * from the person's audit rows of the last 90 days. The line gives the
 * roles, or "not covered" with the actions outside every narrow role, the
 * period and the number of actions it is based on, and says so when the
 * answer rests on the latest rows only. Actions the server could not match
 * are named, never hidden. Nothing here assigns a role: moving a person to a
 * narrow role is the deployment's decision, made with the assignment control
 * beside it.
 *
 * The read needs the audit trail permission as well: a caller without it
 * sees no line, and the page sends no request for it (one per row would
 * only be refused). When the page cannot read the caller's permissions, it
 * asks, and the server decides.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import { useGetAdministratorRoleSuggestion } from '@/shared/api/generated/admin/admin';
import type { AdministratorRoleSuggestion, SuggestedAction } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { adminRoleLabel } from './adminRoleCopy';
import { adminUiPermissionsKnown, adminUiShowsControlFor } from './adminUiConfig';

/** The permission of the audit trail reads, which the suggestion route also needs. */
const AUDIT_TRAIL_VIEW = 'models.admin.audit_trail.view';

function actionNames(actions: readonly SuggestedAction[]): string {
  return actions.map((action) => `${action.method} ${action.route}`).join('; ');
}

function verdict(suggestion: AdministratorRoleSuggestion): string {
  switch (suggestion.state) {
    case 'covered':
      return t('pages.admin.access.suggestion.covered', 'Recent actions are covered by: {{roles}}.', {
        roles: suggestion.roles.map((role) => adminRoleLabel(role.name)).join(', '),
      });
    case 'not_covered':
      return t(
        'pages.admin.access.suggestion.notCovered',
        'Recent actions are not covered by a narrow role. Outside every narrow role: {{actions}}.',
        { actions: actionNames(suggestion.outside) },
      );
    case 'no_actions':
      return t('pages.admin.access.suggestion.none', 'No administrative actions in the last {{days}} days.', {
        days: suggestion.period_days,
      });
    default:
      return t('pages.admin.access.suggestion.unresolved', 'No recent action could be matched to a permission.');
  }
}

function basis(suggestion: AdministratorRoleSuggestion): string {
  if (suggestion.truncated) {
    return t(
      'pages.admin.access.suggestion.truncated',
      'Based on the latest {{count}} actions only, since {{since}}.',
      { count: suggestion.actions, since: (suggestion.oldest_action ?? suggestion.since).slice(0, 10) },
    );
  }
  return t('pages.admin.access.suggestion.period', 'Based on {{count}} actions in the last {{days}} days.', {
    count: suggestion.actions,
    days: suggestion.period_days,
  });
}

export function AccessRoleSuggestion({ userId }: { readonly userId: number }): ReactNode {
  const query = useGetAdministratorRoleSuggestion(userId, {
    query: {
      enabled: !adminUiPermissionsKnown() || adminUiShowsControlFor(AUDIT_TRAIL_VIEW),
      select: (response) => (response.status === 200 ? response.data : undefined),
    },
  });
  const suggestion = query.data;
  if (suggestion === undefined) return null;
  const unknown =
    suggestion.unknown.length === 0
      ? ''
      : ` ${t('pages.admin.access.suggestion.unknown', 'Not matched to a permission: {{actions}}.', {
          actions: actionNames(suggestion.unknown),
        })}`;
  return (
    <Typography
      variant="bodySmall"
      component="div"
      color="role.text"
      sx={{ marginTop: 0.5 }}
      data-testid={`admin-access-suggestion-${String(userId)}`}
    >
      {verdict(suggestion)}
      {suggestion.state === 'no_actions' ? '' : ` ${basis(suggestion)}`}
      {unknown}{' '}
      {t('pages.admin.access.suggestion.readsNote', 'Only changes are recorded, not reads.')}
    </Typography>
  );
}
