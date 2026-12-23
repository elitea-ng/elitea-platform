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
): { readonly allowed: boolean; readonly settled: boolean; readonly failed: boolean } {
  const query = usePermissionList(projectId ?? '', { query: { enabled: projectId !== undefined } });

  const permissions = useMemo(() => {
    // `eliteaFetch` throws instead of resolving with the error envelope, so the declared union never reaches here.
    const list = query.data?.data as Permission[] | undefined;
    if (!list) return new Set<string>();
    return new Set(list.filter((entry) => entry.enabled).map((entry) => entry.name));
  }, [query.data]);

  return { allowed: permissions.has(permission), settled: projectId !== undefined && !query.isPending, failed: query.isError };
}

export interface EditorPageAccess {
  /** The selected project is the public one: the page shows someone else's public entity, with no test chat and no actions. */
  readonly isPublicView: boolean;
  /** The form, the version bar's writes and the Save bar are off: a public view, or no `application.update`. */
  readonly isReadOnly: boolean;
  /** The permission list has answered. Until then the actions stay hidden, so neither role sees the other's controls flash. */
  readonly settled: boolean;
  /** Keep the form disabled: the list has not answered yet, so a Viewer cannot dirty a form that will turn read-only. */
  readonly isPending: boolean;
  /** `isReadOnly || isPending`: what the form and the version bar's writes are disabled on. */
  readonly writesOff: boolean;
}

/**
 * Who may edit on the agent and pipeline editor pages (issue 3509).
 *
 * Both pages used to decide "read-only" from the project alone, so a Viewer of
 * a team project got the owner's editor and a Save the server refused. This
 * also reads `models.applications.application.update`, the string the edit
 * routes are mounted behind.
 *
 * While the list loads the caller is NOT treated as read-only, so an owner
 * sees no read-only layout flash; the form stays disabled (`isPending`) and
 * the actions wait on `settled`, so a Viewer can neither type into it nor see
 * a write control.
 *
 * A FAILED list is not read as "no permission": that would lock an owner out
 * of their own editor with no explanation whenever the read errors. The page
 * stays editable, as it was before this gate, and the server still refuses a
 * write the caller may not make.
 */
export function useEditorPageAccess(
  projectId: string | undefined,
  isPublicView: boolean,
  /** The server has said which project is public (`usePublicProjectStatus`); until then nothing is writable. */
  publicKnown = true,
): EditorPageAccess {
  const update = useApplicationPermissionState(projectId, PERMISSIONS.applications.update);
  const deniedByAnswer = update.settled && !update.failed && !update.allowed;
  const isReadOnly = isPublicView || deniedByAnswer;
  const isPending = !isPublicView && projectId !== undefined && (!update.settled || !publicKnown);
  return { isPublicView, isReadOnly, settled: isPublicView || (update.settled && publicKnown), isPending, writesOff: isReadOnly || isPending };
}
