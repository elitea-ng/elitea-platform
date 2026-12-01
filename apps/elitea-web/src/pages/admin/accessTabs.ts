/**
 * The tabs of Access (ADR-0059 decision 6; R3.9b and R3.9c, issues 2615 and
 * 2616) and which of them a caller is shown. Presentation only: each tab's
 * read is gated by the server, and a refused read says so on the tab.
 */
import { t } from '@/shared/i18n';

import { adminUiPermissionsKnown, adminUiShowsControlFor } from './adminUiConfig';

export const ACCESS_TABS = [
  'administrators',
  'roles',
  'compare',
  'tokens',
  'break-glass',
  'posture',
  'matrix',
] as const;

export type AccessTab = (typeof ACCESS_TABS)[number];

/** The permission that reads the sealed credential list, the break-glass tab's only source. */
const BREAK_GLASS_MANAGE = 'access.breakglass.manage';
/** The names that open the Access reads (the role holders, definitions and tokens). */
const ACCESS_READ = ['access.roles.view', 'admin.auth.users', 'modes.users'] as const;
/** The posture route reads access.roles.view alone. */
const POSTURE_READ = 'access.roles.view';
/** The permission that reads the matrix. */
const MATRIX_VIEW = 'configuration.roles.permissions.view';

function holdsAny(names: readonly string[]): boolean {
  return names.some((name) => adminUiShowsControlFor(name));
}

/**
 * Whether the caller is shown a tab. When the injected list is not the
 * caller's, a tab shows and the server decides, except Break-glass: its read
 * is a security audit event, so it shows only for a stated holder.
 */
function showsTab(tab: AccessTab, known: boolean): boolean {
  switch (tab) {
    case 'break-glass':
      return adminUiShowsControlFor(BREAK_GLASS_MANAGE);
    case 'posture':
      return !known || adminUiShowsControlFor(POSTURE_READ);
    case 'matrix':
      return !known || adminUiShowsControlFor(MATRIX_VIEW);
    case 'administrators':
    case 'roles':
    case 'compare':
    case 'tokens':
      return !known || holdsAny(ACCESS_READ);
  }
}

/** The tab the old `/roles` address opens. */
export const MATRIX_TAB: AccessTab = 'matrix';

/** Whether the visible tabs include the break-glass account. */
export function showsBreakGlassTab(visible: readonly AccessTab[]): boolean {
  return visible.includes('break-glass');
}

export function visibleAccessTabs(): AccessTab[] {
  const known = adminUiPermissionsKnown();
  return ACCESS_TABS.filter((tab) => showsTab(tab, known));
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
 */
export function accessTabLocation(tab: AccessTab): { to: string; search: never; replace: true } {
  return { to: '/access', search: { tab } as never, replace: true };
}

/**
 * A plain link to a tab of Access, for a page whose tests mount no router
 * (Users). It is a full navigation inside the console's base path.
 */
export function accessTabHref(tab: AccessTab): string {
  return `/admin/app/access?tab=${tab}`;
}
