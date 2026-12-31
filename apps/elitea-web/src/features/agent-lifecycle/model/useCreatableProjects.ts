import { useQueries } from '@tanstack/react-query';

import { getPermissionListQueryOptions } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';
import { unwrapList } from '@/shared/api/unwrap';
import { PERMISSIONS } from '@/shared/lib/permissions';

import type { ForkTargetProject } from '../ui/ForkEntityDialog';

/**
 * The most projects whose permission list the dialog reads. Each project costs
 * one request, and all of them start together. Above this count the list is
 * shown whole and the server's 403 answers for a project that refuses.
 */
export const MAX_PERMISSION_CHECKS = 20;

export interface CreatableProjects {
  /** The targets to offer: the projects where the caller can create, and those whose permissions are unknown. */
  readonly projects: readonly ForkTargetProject[];
  /** The permission lists have not all answered yet. */
  readonly isChecking: boolean;
}

/**
 * A fork creates an application in the target project, so only a project
 * where the caller holds `models.applications.applications.create` is a
 * target (#4975). The project list carries no permissions, so this reads each
 * project's own list, only while the dialog is open.
 *
 * A project whose list could not be read stays in the result: a failed read
 * is not "no permission", and the server refuses a fork that is not allowed.
 * So does every project when the list is longer than `MAX_PERMISSION_CHECKS`.
 */
export function useCreatableProjects(
  projects: readonly ForkTargetProject[],
  enabled: boolean,
  required: readonly string[] = [PERMISSIONS.applications.create],
): CreatableProjects {
  const checked = enabled && projects.length <= MAX_PERMISSION_CHECKS;
  const results = useQueries({
    queries: projects.map((project) => ({
      ...getPermissionListQueryOptions(project.id),
      enabled: checked,
    })),
  });
  if (!checked) return { projects, isChecking: false };
  const offered = projects.filter((_, index) => {
    const result = results[index];
    if (result === undefined || result.isError) return true;
    if (result.data === undefined) return false;
    const list = unwrapList<Permission>(result.data, 'fork target permissions');
    return required.every((permission) => list.some((entry) => entry.enabled && entry.name === permission));
  });
  return { projects: offered, isChecking: results.some((result) => result.isPending) };
}
