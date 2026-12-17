/**
 * Browsing the knowledge graph: the entity list, however it was narrowed.
 *
 * ONE HOOK FOR FOUR TOOLS, because they answer the same thing — a list of
 * entities — and the screen must not make the user learn which tool their
 * question maps to. The filter decides:
 *
 *   a query          → `search_graph`             (token matching)
 *   a type           → `list_entities_by_type`
 *   a layer          → `list_entities_by_layer`
 *   a source         → `list_entities_by_source`
 *   nothing at all   → `search_graph` with an empty query, which the provider
 *                      reads as "everything"
 *
 * ONLY ONE READ RUNS. Calling all four and merging would multiply the load on
 * the engine by four for a screen that shows one list, and the four disagree
 * about ordering, so the merged list would have no order at all.
 *
 * THE PROVIDER DOES THE FILTERING, not this hook. `search_graph` takes
 * `entity_type`, `layer` and `source_toolkit` as arguments; narrowing a fetched
 * page in the browser would filter the FIRST `top_k` rows and report the result
 * as the whole graph — which reads as "there are three classes" on a graph with
 * three hundred.
 */
import { useCallback, useEffect, useMemo, useState } from 'react';

import {
  INVENTORY_FAMILY,
  inventoryDocuments,
  useInventoryTool,
  type InventoryEntity,
  type InventoryTarget,
} from '@/entities/inventory';

/** The orders the engine sorts a list by; '' keeps the tool's own order. */
export type GraphSort = '' | 'name' | 'type' | 'degree' | 'score';

/** How the list is narrowed and ordered. Every field is optional; an empty filter lists everything. */
export interface GraphFilter {
  readonly query: string;
  readonly entityType: string;
  readonly layer: string;
  readonly sourceToolkit: string;
  readonly sort: GraphSort;
}

/** Which page of the filtered list: 1-based, and its size. */
export interface GraphPaging {
  readonly page: number;
  readonly size: number;
}

/** The empty filter: everything the graph holds, in the tool's own order. */
export const EMPTY_GRAPH_FILTER: GraphFilter = {
  query: '',
  entityType: '',
  layer: '',
  sourceToolkit: '',
  sort: '',
};

/** The page sizes the list offers; the first is the default. */
export const GRAPH_PAGE_SIZES: readonly number[] = [25, 50, 100];

/**
 * `search_graph` in JSON mode answers the WHOLE edge set of the graph beside
 * its matches unless told not to: the engine defaults `show_all_edges` to
 * true (libs/rust/inventory-core/src/retrieval/inventory_tools.rs). The list
 * renders entities and nothing else, so every list read downloaded every edge
 * and threw it away (#3969). Sent on every `search_graph` call, the
 * empty-query "everything" read included.
 */
const LIST_EDGES = { show_all_edges: false } as const;

/** The paging arguments one read carries: `offset`, and `sort` only when set. */
function pagingParams(filter: GraphFilter, paging: GraphPaging): Record<string, unknown> {
  return {
    offset: Math.max(0, (paging.page - 1) * paging.size),
    ...(filter.sort === '' ? {} : { sort: filter.sort }),
  };
}

/** `source_toolkit` only when set: an empty string invites a reader to believe it clears a configured one. */
function sourceParam(filter: GraphFilter): Record<string, unknown> {
  return filter.sourceToolkit === '' ? {} : { source_toolkit: filter.sourceToolkit };
}

/** Which tool answers this filter, and with which arguments. */
export function toolForFilter(
  filter: GraphFilter,
  paging: GraphPaging,
): { readonly tool: string; readonly params: Record<string, unknown> } {
  const page = pagingParams(filter, paging);
  // A search, or a type AND a layer: each listing tool narrows by one facet
  // (and the source), so two facets go to `search_graph`, whose empty query
  // matches everything and which applies every filter it is given.
  if (filter.query.trim() !== '' || (filter.entityType !== '' && filter.layer !== '')) {
    return {
      tool: 'search_graph',
      params: {
        query: filter.query.trim(),
        top_k: paging.size,
        ...page,
        ...LIST_EDGES,
        ...(filter.entityType === '' ? {} : { entity_type: filter.entityType }),
        ...(filter.layer === '' ? {} : { layer: filter.layer }),
        ...sourceParam(filter),
      },
    };
  }
  if (filter.entityType !== '') {
    return {
      tool: 'list_entities_by_type',
      params: { entity_type: filter.entityType, limit: paging.size, ...page, ...sourceParam(filter) },
    };
  }
  if (filter.layer !== '') {
    return {
      tool: 'list_entities_by_layer',
      params: { layer: filter.layer, limit: paging.size, ...page, ...sourceParam(filter) },
    };
  }
  if (filter.sourceToolkit !== '') {
    return {
      tool: 'list_entities_by_source',
      params: { source_toolkit: filter.sourceToolkit, limit: paging.size, ...page },
    };
  }
  // The empty query is the provider's own "everything": its matcher treats it
  // as matching every entity. A screen that refused to read without a filter
  // would open on nothing and give the user no way to see what is there.
  return { tool: 'search_graph', params: { query: '', top_k: paging.size, ...page, ...LIST_EDGES } };
}

/** What the entity list renders. */
export interface GraphBrowserView {
  readonly entities: readonly InventoryEntity[];
  /** The matches before the page was cut, or null when the engine did not say. */
  readonly total: number | null;
  readonly isPending: boolean;
  readonly error: string | null;
  /** Which tool answered — shown so a reader can tell a search from a listing. */
  readonly tool: string;
  /** The graph changed since this filter's first page was read (#3971). */
  readonly revisionChanged: boolean;
  /** Forget the revision this filter started from: the caller re-reads from page 1. */
  readonly acknowledgeRevision: () => void;
}

/** The revision a filter's pages started from. */
interface RevisionBaseline {
  readonly key: string;
  readonly revision: number;
}

export function useGraphBrowser(
  target: InventoryTarget,
  filter: GraphFilter,
  paging: GraphPaging,
  options: { readonly enabled?: boolean } = {},
): GraphBrowserView {
  const { tool, params } = useMemo(() => toolForFilter(filter, paging), [filter, paging]);
  const query = useInventoryTool(target, INVENTORY_FAMILY, tool, params, {
    enabled: options.enabled ?? true,
  });
  const document = query.data?.document;
  const entities = useMemo(() => inventoryDocuments.entities(document), [document]);
  const page = inventoryDocuments.page(document);

  // The baseline is per FILTER, not per page: moving to page 2 must compare
  // against page 1's revision, and a new filter starts a new baseline.
  const filterKey = JSON.stringify(filter);
  const [baseline, setBaseline] = useState<RevisionBaseline | null>(null);
  useEffect(() => {
    if (page.revision === null) return;
    if (baseline === null || baseline.key !== filterKey) setBaseline({ key: filterKey, revision: page.revision });
  }, [page.revision, filterKey, baseline]);
  const revisionChanged =
    baseline !== null && baseline.key === filterKey && page.revision !== null && page.revision !== baseline.revision;
  const acknowledgeRevision = useCallback(() => {
    setBaseline(null);
  }, []);

  return {
    entities,
    total: page.total,
    isPending: query.isPending && query.fetchStatus !== 'idle',
    error: query.error instanceof Error ? query.error.message : null,
    tool,
    revisionChanged,
    acknowledgeRevision,
  };
}
