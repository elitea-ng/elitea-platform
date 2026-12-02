/**
 * Which break-glass halves a page shows (ADR-0059 decision 5; R3.10a, R3.11,
 * R3.3b). Presentation only, from the permission list the console was served
 * with (`window.admin_ui_config.permissions`, see `./adminUiConfig`): the
 * server answers every call for itself.
 */
import { adminUiPermissionsKnown, adminUiShowsControlFor } from './adminUiConfig';

/** The break-glass permissions, by the server's names (`internal/adminaccess`). */
export const BREAK_GLASS_PERMISSION = {
  request: 'access.breakglass.request',
  approve: 'access.breakglass.approve',
  review: 'access.breakglass.review',
  manage: 'access.breakglass.manage',
} as const;

/**
 * The permissions of the elevation list (`GET /admin/access/elevations`, the
 * history and the review queue), any one of which opens it: the server reads
 * `access.roles.view` or one of the two broader names it narrows, not a
 * break-glass permission.
 */
const ELEVATION_LIST_PERMISSIONS: readonly string[] = ['access.roles.view', 'admin.auth.users', 'modes.users'];

/** The caller may read the elevation list: the list is unknown, or it holds one of its permissions. */
export function elevationListMayUse(): boolean {
  return ELEVATION_LIST_PERMISSIONS.some(breakGlassMayUse);
}

/** The caller holds one of the elevation list's permissions, by a known list. */
export function elevationListHolds(): boolean {
  return ELEVATION_LIST_PERMISSIONS.some(breakGlassHolds);
}

/**
 * A page half: shown when the console was served the permission, or does
 * not know the list (the server then refuses what the caller may not do).
 */
export function breakGlassMayUse(permission: string): boolean {
  return !adminUiPermissionsKnown() || adminUiShowsControlFor(permission);
}

/**
 * A queue or a prompt that waits for the caller (Home): shown only when the
 * list is known and holds the permission, so an unknown list never shows a
 * queue the caller may not act on.
 */
export function breakGlassHolds(permission: string): boolean {
  return adminUiPermissionsKnown() && adminUiShowsControlFor(permission);
}
