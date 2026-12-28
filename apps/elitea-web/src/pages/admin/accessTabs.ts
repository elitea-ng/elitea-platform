/**
 * The tabs of Access (ADR-0059 decision 6; R3.9b and R3.9c, issues 2615 and
 * 2616) and which of them a caller is shown. Presentation only: each tab's
 * read is gated by the server, and a refused read says so on the tab.
 *
 * The reserved break-glass account and the sealed credentials are no tab of
 * Access any more (issue 4200): Security > Break-glass is their one home, and
 * Access shows a card that links there (`./AccessBreakGlassCard`).
 */
import { t } from '@/shared/i18n';

import type { HoldsAction } from './breakGlassPermissions';
import { CONSOLE_BASE_PATH } from '@/shared/config/consoleBase';

const ACCESS_TABS = [
  'administrators',
  'roles',
  'compare',
  'tokens',
  'posture',
  'matrix',
  // The session policy and the entitlement export (issue 4788).
  'settings',
] as const;

export type AccessTab = (typeof ACCESS_TABS)[number];

/**
 * Whether the caller is shown a tab, from the capability document's actions.
 * While the document is unknown a tab shows and the server decides.
 */
function showsTab(tab: AccessTab, holds: HoldsAction, hasSettings: boolean): boolean {
  switch (tab) {
    case 'settings':
      return hasSettings;
    case 'matrix':
      return holds('role_permissions_view') !== false;
    case 'administrators':
    case 'posture':
    case 'roles':
    case 'compare':
    case 'tokens':
      return holds('access_read') !== false;
  }
}

/** The tab the old `/roles` address opens. */
export const MATRIX_TAB: AccessTab = 'matrix';

export function visibleAccessTabs(holds: HoldsAction, hasSettings = false): AccessTab[] {
  return ACCESS_TABS.filter((tab) => showsTab(tab, holds, hasSettings));
}

export function accessTabLabel(tab: AccessTab): string {
  switch (tab) {
    case 'administrators':
      return t('pages.admin.access.tab.administrators', 'Administrators');
    case 'roles':
      return t('pages.admin.access.tab.roles', 'Roles');
    case 'compare':
      return t('pages.admin.access.tab.compare', 'Compare');
    case 'tokens':
      return t('pages.admin.access.tab.tokens', 'Tokens');
    case 'posture':
      return t('pages.admin.access.tab.posture', 'Posture');
    case 'matrix':
      return t('pages.admin.access.tab.matrix', 'Matrix');
    case 'settings':
      return t('pages.admin.access.tab.settings', 'Settings');
  }
}

/**
 * The navigation to a tab of Access. The admin route tree is built by hand
 * (`./router`), so the router's generated route types, which describe the
 * main app, do not know `/access`: the target is typed loosely here, once.
 * A tab click adds a history entry, so Back returns to the previous tab; the
 * `/roles` redirect replaces its own.
 */
export function accessTabLocation(tab: AccessTab, replace = false): { to: string; search: never; replace: boolean } {
  return { to: '/access', search: { tab } as never, replace };
}

/**
 * A plain link to a tab of Access, for a page whose tests mount no router
 * (Users). It is a full navigation inside the console's base path.
 */
export function accessTabHref(tab: AccessTab): string {
  return `${CONSOLE_BASE_PATH}/access?tab=${tab}`;
}
