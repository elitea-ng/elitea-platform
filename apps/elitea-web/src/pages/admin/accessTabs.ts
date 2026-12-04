/**
 * The tabs of Access (ADR-0059 decision 6; R3.9b and R3.9c, issues 2615 and
 * 2616) and which of them a caller is shown. Presentation only: each tab's
 * read is gated by the server, and a refused read says so on the tab.
 */
import { t } from '@/shared/i18n';

import type { HoldsAction } from './breakGlassPermissions';

const ACCESS_TABS = [
  'administrators',
  'roles',
  'compare',
  'tokens',
  'break-glass',
  'posture',
  'matrix',
] as const;

export type AccessTab = (typeof ACCESS_TABS)[number];

/**
 * Whether the caller is shown a tab, from the capability document's actions.
 * While the document is unknown a tab shows and the server decides, except
 * Break-glass: reading the sealed credential list is a security audit event,
 * so it shows only for a stated holder of `break_glass_manage`.
 */
function showsTab(tab: AccessTab, holds: HoldsAction): boolean {
  switch (tab) {
    case 'break-glass':
      return holds('break_glass_manage') === true;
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

/** Whether the visible tabs include the break-glass account. */
export function showsBreakGlassTab(visible: readonly AccessTab[]): boolean {
  return visible.includes('break-glass');
}

export function visibleAccessTabs(holds: HoldsAction): AccessTab[] {
  return ACCESS_TABS.filter((tab) => showsTab(tab, holds));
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
    case 'break-glass':
      return t('pages.admin.access.tab.breakGlass', 'Break-glass account');
    case 'posture':
      return t('pages.admin.access.tab.posture', 'Posture');
    case 'matrix':
      return t('pages.admin.access.tab.matrix', 'Matrix');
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
  return `/admin/app/access?tab=${tab}`;
}
