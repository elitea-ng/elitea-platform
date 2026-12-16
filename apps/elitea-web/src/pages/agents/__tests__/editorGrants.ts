import { getPermissionListMockHandler } from '@/shared/api/generated/auth/auth.msw';
import { PERMISSIONS } from '@/shared/lib/permissions';

/**
 * The agent editor's write rights as the RBAC seed grants them to a project
 * owner (shared migration 0068: admin and editor, not viewer). The editor is
 * read-only without `application.update` (issue 3509), and the generated
 * default answers random names, so a suite that edits must grant these.
 */
export const EDITOR_GRANT_NAMES: readonly string[] = [
  PERMISSIONS.applications.update,
  PERMISSIONS.applications.delete,
  PERMISSIONS.applications.publish,
  'models.applications.unpublish.post',
  PERMISSIONS.applications.fork,
  PERMISSIONS.applications.export,
];

/** What the Viewer in issue 3509 holds of the same set: export and fork, no update, no delete, no publish. */
export const VIEWER_EDITOR_GRANTS: readonly string[] = [PERMISSIONS.applications.export, PERMISSIONS.applications.fork];

export function editorGrants(names: readonly string[] = EDITOR_GRANT_NAMES) {
  return getPermissionListMockHandler(names.map((name) => ({ name, enabled: true })));
}
