/**
 * `resolveIndexesTabVisibility` bound to the real toolkit-type schema map.
 *
 * Exists so `pages/toolkits/EditToolkit.tsx` needs ONE public symbol rather
 * than three: the type-schema lookup runs on `useGetCurrentToolkitSchemas`,
 * which is intra-slice here and unreachable from `pages/` (R-L3 —
 * `no-deep-slice-import`). See `../helpers/indexesTabVisibility.ts` for the
 * rule being applied and the baseline citation.
 */
import { useMemo } from 'react';

import { indexBuildBlockedReason } from '../../indexes/lib/helpers/indexGates';
import { resolveIndexesTabVisibility } from '../helpers/indexesTabVisibility';
import type { IndexesTabVisibility } from '../helpers/indexesTabVisibility';
import { useGetCurrentToolkitSchemas } from './useGetCurrentToolkitSchemas.hooks';

export interface UseIndexesTabVisibilityParams {
  /** True on the `/mcps/:tab/:mcpId` route. */
  readonly isMCP: boolean;
  /** The toolkit instance's own `type` (e.g. `artifact`, `github`). */
  readonly toolkitType: string | undefined;
  /** The toolkit instance's `settings.selected_tools` as the editor holds it (unsaved edits included). */
  readonly selectedTools: unknown;
  /** The SAVED toolkit's `settings.selected_tools` — what the server's index start checks (issue 3474). */
  readonly savedSelectedTools?: unknown;
}

export interface UseIndexesTabVisibilityResult extends IndexesTabVisibility {
  /** True while the type-schema map is still loading — the tab stays hidden until it settles, so it never flashes in and back out. */
  readonly isResolving: boolean;
  /** Issue 3474: `indexBuildBlockedReason` of the SAVED selection, so an unsaved edit neither unlocks nor locks a build the server judges. */
  readonly buildBlockedReason: string | null;
}

export function useIndexesTabVisibility(params: UseIndexesTabVisibilityParams): UseIndexesTabVisibilityResult {
  const { isMCP, toolkitType, selectedTools, savedSelectedTools } = params;

  // `skip` on the MCP route: the tab is hidden there regardless, so there is
  // no reason to issue the request at all.
  const { toolkitSchemas, isFetching } = useGetCurrentToolkitSchemas({ skip: isMCP });

  return useMemo(() => {
    const resolved = resolveIndexesTabVisibility({
      isMCP,
      toolkitTypeSchema: toolkitType === undefined ? undefined : toolkitSchemas?.[toolkitType],
      selectedTools,
    });
    const isResolving = !isMCP && (isFetching || toolkitSchemas === undefined || toolkitType === undefined);
    // `unavailableReason` passes through untouched: it is a property of the
    // TYPE, not of this screen, and the tab is deliberately still offered so
    // the reason has somewhere to be read (see the helper's own doc comment).
    const buildBlockedReason = indexBuildBlockedReason({ settings: { selected_tools: savedSelectedTools } });
    return { ...resolved, hidden: resolved.hidden || isResolving, isResolving, buildBlockedReason };
  }, [isMCP, toolkitType, toolkitSchemas, isFetching, selectedTools, savedSelectedTools]);
}
