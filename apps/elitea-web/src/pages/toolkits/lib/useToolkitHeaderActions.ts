/**
 * The toolkit edit page's HEADER actions: the Export/Delete/Fork permission gate
 * of the More actions menu (`../ui/ToolkitActionsMenu.tsx`). Its Copy link row is
 * `useCopyLinkMenuItem` in `@/shared/ui/ControlsDropdown`: the skill page uses it
 * too (issue 3399).
 *
 * Both used to live in `../EditToolkit.tsx`. They moved here unchanged when
 * that page gained its Save/Cancel control and went over the §3.5 400-line
 * budget — same "split for the budget, nothing else" move the page already
 * made for `IndexesTabPanel`. Their reasoning is preserved verbatim below.
 */
import { useMemo } from 'react';

import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';
import { PERMISSIONS } from '@/shared/lib/permissions';

interface ToolkitActionPermissions {
  readonly canExport: boolean;
  readonly canDelete: boolean;
  /** Fork: `models.applications.fork.post` in the project the toolkit lives in. */
  readonly canFork: boolean;
}

/**
 * Regression fix (parity-review finding R2): the baseline's
 * `ToolkitsControls.jsx` (lines 55-69) builds its Export/Delete kebab-menu
 * items with `disabled: !checkPermission(PERMISSIONS.applications.export) ||
 * !checkPermission(PERMISSIONS.toolkits.export)` (and the analogous
 * `applications.delete`/`toolkits.delete` pair) via `useCheckPermission()`,
 * computed fresh on every render. `DeleteToolkitButton`/`ExportToolkitButton`
 * (`features/toolkits/ui/*.tsx`, both outside this cluster's file scope)
 * already accept a `disabled` prop (defaulting to `false`) but their own doc
 * comments disclose "no `useCheckPermission`/`validatePermission`… port"
 * exists internally — this page (the only real caller) is where that gate
 * belongs instead. Local, not a shared hook: same "duplication is two
 * lines, not worth threading a new shared primitive through for" reasoning
 * `features/agents/lib/useHasPermission.ts`'s own doc comment gives for the
 * identical `usePermissionList` + `Set` composition (`no-upward-from-features`
 * bars THAT file from being reached from `pages/` anyway — a `features/`
 * slice's internals are off-limits to `pages/` regardless of which slice).
 */
export function useToolkitActionPermissions(projectId: string | undefined): ToolkitActionPermissions {
  const query = usePermissionList(projectId ?? '', { query: { enabled: projectId !== undefined } });

  return useMemo(() => {
    // `query.data.data`'s declared type includes the error-envelope variant —
    // never actually reachable here, since `eliteaFetch` throws instead of
    // resolving with it (mutator.ts's §3.6 unwrap contract).
    const list = query.data?.data as Permission[] | undefined;
    const granted = new Set((list ?? []).filter((entry) => entry.enabled).map((entry) => entry.name));
    return {
      canExport: granted.has(PERMISSIONS.applications.export) && granted.has(PERMISSIONS.toolkits.export),
      canDelete: granted.has(PERMISSIONS.applications.delete) && granted.has(PERMISSIONS.toolkits.delete),
      canFork: granted.has(PERMISSIONS.toolkits.fork),
    };
  }, [query.data]);
}
