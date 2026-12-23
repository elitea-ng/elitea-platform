import { useRouteContext } from '@tanstack/react-router';

import { useIsPublicProject as useIsPublicProjectShared } from '@/shared/lib/hooks/usePublicProjectId';

/**
 * Local copies of the "read the current user / selected project id from the
 * router's root `auth` context" seam (`src/app/router-context.ts`, unit
 * R1/R2). NOT imported from `src/features/apps/api/useSelectedProjectId.ts`
 * — that file has no `index.ts` yet (mid-flight sibling unit as of this
 * unit's implementation) and, even once it does, cross-feature imports
 * would still be wrong (a `features/` slice's internals are not another
 * `features/` slice's or a `pages/` unit's to import — only through that
 * slice's own public API, R-L3). This is the SAME gap that sibling unit
 * independently hit and documented for `features/apps` — a cross-cutting
 * absence of a shared/entities primitive for "selected project id" /
 * "current user" that, per that unit's own doc comment, "almost certainly
 * blocks every OTHER Wave-2 `A*` unit the same way, not just this one."
 * Confirmed here. Flagged again in the A12 report.
 *
 * `strict: false` reads the ROOT's merged context from any component under
 * `<RouterProvider>` without naming a specific route (verified against the
 * installed `@tanstack/router-core@1.170.18` types — `StrictOrFrom`).
 */

/** Structural, not nominal — only requires the two methods this file calls. */
interface UserPublicRouterContext {
  readonly auth?: {
    readonly getSelectedProjectId?: () => string | undefined;
    readonly getUser?: () => { readonly permissions?: readonly string[] } | undefined;
  };
}

function isUserPublicRouterContext(value: unknown): value is UserPublicRouterContext {
  return typeof value === 'object' && value !== null;
}

/** Pure extraction — unit-tested directly, no router mount needed. */
export function selectProjectId(context: unknown): string | undefined {
  if (!isUserPublicRouterContext(context)) return undefined;
  return context.auth?.getSelectedProjectId?.();
}

/** Pure extraction — unit-tested directly, no router mount needed. */
export function selectPermissions(context: unknown): readonly string[] {
  if (!isUserPublicRouterContext(context)) return [];
  return context.auth?.getUser?.()?.permissions ?? [];
}

export function useSelectedProjectId(): string | undefined {
  const context: unknown = useRouteContext({ strict: false });
  return selectProjectId(context);
}

export function useCurrentUserPermissions(): readonly string[] {
  const context: unknown = useRouteContext({ strict: false });
  return selectPermissions(context);
}

/**
 * The server's `public_project_id` first, the build-time id as the fallback
 * (#3962: the same answer the settings menu and the Environment page use),
 * with "no project selected" meaning "the public catalog": `projectId` is
 * `undefined` for an anonymous visitor or before a project is selected, and
 * this page shows an author's PUBLIC profile to exactly that audience. Saying
 * "not public" there would route the panels to an owner-scoped list and a
 * claim ("has not created anything yet") the viewer has no basis to make;
 * `true` routes them to the disclosed-safe "cannot be shown here" message.
 */
export function useIsPublicProject(projectId: string | undefined): boolean {
  const isPublic = useIsPublicProjectShared(projectId);
  return projectId === undefined ? true : isPublic;
}
