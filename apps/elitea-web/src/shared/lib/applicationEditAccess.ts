import { useMemo } from 'react';

import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';

import { PERMISSIONS } from './permissions';

/**
 * Whether the caller may edit an agent or a pipeline in the editors that read
 * this module (the agent editor and the pipeline editor): not when it is
 * published, otherwise when they hold `application.update`. It replaces two
 * private copies of the same rule. A pure refactor: no behaviour changed.
 * Other surfaces (`features/chat-input`) still carry their own permission check.
 */
export function canEditApplication(isPublished: boolean, hasEditPermission: boolean): boolean {
  return !isPublished && hasEditPermission;
}

/** `settled` is false until the permission list answered (or failed), so a caller can tell "not yet known" from "no". */
export function useApplicationPermissionState(
  projectId: string | undefined,
  permission: string,
): { readonly allowed: boolean; readonly settled: boolean } {
  const query = usePermissionList(projectId ?? '', { query: { enabled: projectId !== undefined } });

  const permissions = useMemo(() => {
    // `eliteaFetch` throws instead of resolving with the error envelope, so the declared union never reaches here.
    const list = query.data?.data as Permission[] | undefined;
    if (!list) return new Set<string>();
    return new Set(list.filter((entry) => entry.enabled).map((entry) => entry.name));
  }, [query.data]);

  return { allowed: permissions.has(permission), settled: projectId !== undefined && !query.isPending };
}

export interface EditorPageAccess {
  /** The selected project is the public one: the page shows someone else's public entity, with no test chat and no actions. */
  readonly isPublicView: boolean;
  /** The form, the version bar's writes and the Save bar are off: a public view, or no `application.update`. */
  readonly isReadOnly: boolean;
  /** The permission list has answered. Until then the actions stay hidden, so neither role sees the other's controls flash. */
  readonly settled: boolean;
}

/**
 * Who may edit on the agent and pipeline editor pages (issue 3509).
 *
 * Both pages used to decide "read-only" from the project alone, so a Viewer of
 * a team project got the owner's editor and a Save the server refused. This
 * also reads `models.applications.application.update`, the string the edit
 * routes are mounted behind.
 *
 * While the list loads the caller is NOT treated as read-only, and the actions
 * wait on `settled`: an owner sees no read-only flash and a Viewer sees no
 * write control.
 */
export function useEditorPageAccess(projectId: string | undefined, isPublicView: boolean): EditorPageAccess {
  const update = useApplicationPermissionState(projectId, PERMISSIONS.applications.update);
  return {
    isPublicView,
    isReadOnly: isPublicView || (update.settled && !update.allowed),
    settled: isPublicView || update.settled,
  };
}
