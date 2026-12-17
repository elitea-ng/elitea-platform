/**
 * The values the filters can be set to: the types, layers and sources this
 * graph actually holds.
 *
 * IT READS `get_stats`, WHICH THE STATISTICS PANEL ALSO READS, and that is one
 * network request rather than two. `useInventoryTool` keys a read by
 * project, toolkit, family, tool and arguments, so two features asking the same
 * question share one cache entry and one invocation. Passing the facets down
 * from a common parent would have been the alternative, and it would have made
 * the browser unusable on its own.
 *
 * A FILTER MUST NOT OFFER A VALUE THE GRAPH DOES NOT HOLD. Hard-coding the
 * legacy type list — `class`, `function`, `service`, … — would offer a user
 * fourteen choices of which two return rows, and the twelve empty ones look
 * like a broken graph rather than an inapplicable filter.
 */
import { useMemo } from 'react';

import {
  INVENTORY_FAMILY,
  inventoryDocuments,
  useInventoryTool,
  type InventoryCount,
  type InventoryTarget,
} from '@/entities/inventory';

/**
 * What the filter controls offer, with the counts `get_stats` reports
 * (#3971). Sources carry no count: `get_stats` names them and does not count
 * them.
 */
export interface GraphFacets {
  readonly types: readonly InventoryCount[];
  readonly layers: readonly InventoryCount[];
  readonly sources: readonly string[];
  /** The graph's node count, or null before the read answers (the default tab waits on it). */
  readonly nodeCount: number | null;
  readonly isPending: boolean;
  readonly isError: boolean;
}

export function useGraphFacets(
  target: InventoryTarget,
  options: { readonly enabled?: boolean } = {},
): GraphFacets {
  const query = useInventoryTool(target, INVENTORY_FAMILY, 'get_stats', {}, {
    enabled: options.enabled ?? true,
  });

  return useMemo(() => {
    const stats = inventoryDocuments.stats(query.data?.document);
    return {
      types: stats.byType,
      layers: stats.byLayer,
      sources: stats.sourceToolkits,
      nodeCount: stats.nodeCount,
      isPending: query.isPending && query.fetchStatus !== 'idle',
      isError: query.isError,
    };
  }, [query.data, query.isPending, query.fetchStatus, query.isError]);
}
