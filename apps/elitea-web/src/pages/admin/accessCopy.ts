/**
 * The words of the Access page (R3.6, R3.9a; issues 2537 and 2540): the
 * label of a console item a role opens, a role's seed status, and the reason
 * a role cannot be assigned, keyed on the server's refusal code. The server
 * decides each of these (`GET /console/access/role-definitions`); this module
 * only names them.
 */
import { t } from '@/shared/i18n';

import { adminConsoleNavItems } from './adminConsoleAreas';

/** Items with no navigation entry of their own, or named by their tab: Configuration tabs, Identity trust, Credentials and Audit tabs. */
function tabItemLabels(): Readonly<Record<string, string>> {
  return {
    'providers-models': t('pages.admin.access.item.providersModels', 'Providers and models'),
    'models-pricing': t('pages.admin.access.item.modelsPricing', 'Models and pricing'),
    'tool-prices': t('pages.admin.access.item.toolPrices', 'Tool prices'),
    usage: t('pages.admin.access.item.usage', 'Usage'),
    logs: t('pages.admin.access.item.logs', 'Logs'),
    'identity-trust': t('pages.admin.access.item.identityTrust', 'Identity trust'),
    // The second pages of Credentials and Audit (issue 4200), and the names of their first tabs.
    'credential-inventory': t('pages.admin.nav.credentialInventory', 'Credential inventory'),
    'permission-trimming': t('pages.admin.nav.permissionTrimming', 'Permission trimming'),
    'audit-trail': t('pages.admin.nav.audit', 'Audit Trail'),
    'access-history': t('pages.admin.console.item.access-history', 'Access history'),
  };
}

/** The label of a console item; its id when this build does not know it. */
export function consoleItemLabel(itemId: string): string {
  // A tab names the page the role opens, not the merged item it sits in.
  const tab = tabItemLabels()[itemId];
  if (tab !== undefined) return tab;
  return adminConsoleNavItems().find((candidate) => candidate.id === itemId)?.label ?? itemId;
}

/** A role's seed status, as the server names it. */
export function roleStatusLabel(status: string): string {
  switch (status) {
    case 'built_in':
      return t('pages.admin.access.status.builtIn', 'Built-in');
    case 'as_found':
      return t('pages.admin.access.status.asFound', 'Built-in, kept as found');
    case 'unassignable':
      return t('pages.admin.access.status.unassignable', 'Never assigned');
    default:
      return t('pages.admin.access.status.custom', 'Custom');
  }
}

/**
 * Why the caller cannot give or take the role: the one place the Access page
 * names a refusal code of the role rules (#2555, R0.8a), for the Roles tab
 * and the assignment control of the Administrators tab alike.
 */
export function refusalLabel(code: string | undefined): string {
  switch (code) {
    case 'role_self_assignment':
      return t('pages.admin.access.refusal.self', 'You cannot change your own administration roles.');
    case 'role_super_admin_required':
      return t('pages.admin.access.refusal.superAdmin', 'Only a global administrator assigns this role.');
    case 'role_set_locked':
      return t('pages.admin.access.refusal.locked', 'This role is never assigned.');
    case 'role_permission_not_held':
      return t('pages.admin.access.refusal.notHeld', 'You do not hold every permission of this role.');
    case undefined:
    default:
      return t('pages.admin.access.refusal.other', 'You cannot assign this role.');
  }
}
