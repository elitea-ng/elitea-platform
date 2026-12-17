/**
 * The workspace's view, as the URL holds it (#3971, #3972).
 *
 * EVERYTHING A USER WOULD SHARE IS IN THE URL: the tab, the search, the list's
 * facets, sort, page and page size, the open entity, and the graph's seed,
 * depth and limit. Reloading restores the view, a copied URL reproduces it,
 * and Back steps through the filter changes. The route validates the keys
 * (`pickParams`); this module turns the strings into a typed view and back.
 *
 * A FILTER CHANGE RESETS THE PAGE. Page 7 of "type: class" means nothing for
 * "type: function", and keeping it would land the user on an empty page.
 */
import type { GraphFilter, GraphPaging, GraphSort } from '@/features/inventory-browser';
import { GRAPH_LIMITS } from '@/features/inventory-graph';

/** The workspace tabs, in their order on screen. */
export type WorkspaceTab = 'graph' | 'entities' | 'sources' | 'stats';

const TABS: readonly WorkspaceTab[] = ['graph', 'entities', 'sources', 'stats'];
const SORTS: readonly GraphSort[] = ['name', 'type', 'degree', 'score'];
const SIZES: readonly number[] = [25, 50, 100];

/** The URL keys the workspace reads and writes. */
type InventorySearchKey =
  | 'tab'
  | 'q'
  | 'type'
  | 'layer'
  | 'source'
  | 'sort'
  | 'page'
  | 'size'
  | 'entity'
  | 'seed'
  | 'depth'
  | 'limit';

/** The raw URL values; a missing key is ''. */
export type InventorySearch = Partial<Readonly<Record<InventorySearchKey, string>>>;

/** A change to the URL: '' removes a key. */
export type InventorySearchPatch = Partial<Readonly<Record<InventorySearchKey, string>>>;

/** The view, typed. */
export interface InventoryView {
  /** The tab the URL names, or null for "the default". */
  readonly tab: WorkspaceTab | null;
  readonly filter: GraphFilter;
  readonly paging: GraphPaging;
  readonly entity: string;
  readonly seed: string;
  readonly depth: number;
  readonly limit: number;
}

function intIn(raw: string | undefined, allowed: readonly number[], fallback: number): number {
  const value = Number(raw);
  return allowed.includes(value) ? value : fallback;
}

/** The typed view of the URL's strings; an unknown value falls back to its default. */
export function parseView(search: InventorySearch): InventoryView {
  const tab = TABS.find((candidate) => candidate === search.tab) ?? null;
  const sort = SORTS.find((candidate) => candidate === search.sort) ?? '';
  const page = Math.max(1, Math.trunc(Number(search.page)) || 1);
  return {
    tab,
    filter: {
      query: search.q ?? '',
      entityType: search.type ?? '',
      layer: search.layer ?? '',
      sourceToolkit: search.source ?? '',
      sort,
    },
    paging: { page, size: intIn(search.size, SIZES, SIZES[0] ?? 25) },
    entity: search.entity ?? '',
    seed: search.seed ?? '',
    depth: intIn(search.depth, [1, 2, 3], 1),
    limit: intIn(search.limit, GRAPH_LIMITS, GRAPH_LIMITS[0] ?? 500),
  };
}

/** The patch a new filter writes: every facet, and the page back to 1. */
export function filterPatch(filter: GraphFilter): InventorySearchPatch {
  return {
    q: filter.query,
    type: filter.entityType,
    layer: filter.layer,
    source: filter.sourceToolkit,
    sort: filter.sort,
    page: '',
  };
}

/** The patch a page change writes: page 1 and the default size are written as absent. */
export function pagingPatch(paging: GraphPaging): InventorySearchPatch {
  return {
    page: paging.page <= 1 ? '' : String(paging.page),
    size: paging.size === SIZES[0] ? '' : String(paging.size),
  };
}

/**
 * The tab the workspace opens on (#3972): the URL's when it names one;
 * otherwise Graph when the graph holds entities and Sources when it holds
 * none — or cannot be read, since Sources is where a broken inventory is
 * mended. Null while the graph's size is still unknown.
 */
export function openingTab(
  view: InventoryView,
  stats: { readonly nodeCount: number | null; readonly isPending: boolean; readonly isError: boolean },
): WorkspaceTab | null {
  if (view.tab !== null) return view.tab;
  if (stats.isError) return 'sources';
  if (stats.isPending) return null;
  return stats.nodeCount !== null && stats.nodeCount > 0 ? 'graph' : 'sources';
}
