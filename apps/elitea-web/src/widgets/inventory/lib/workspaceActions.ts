/**
 * What every control of the workspace does, as one table (#3971, #3972).
 *
 * NEARLY EVERY ACTION IS A URL CHANGE. A tab, a search, a facet, a page, a
 * seed, a depth: each is written to the URL, and the view follows the URL —
 * so Back undoes it and a copied link reproduces it. Two rules shape the
 * writes:
 *
 *  - a FILTER change resets the page (`filterPatch`);
 *  - a SELECTION replaces the history entry instead of pushing one, so Back
 *    steps through the filters a user set, not every row they clicked.
 */
import type { InventoryEntity } from '@/entities/inventory';
import type { EntityRowActions, GraphBrowserView, GraphFilter, GraphPaging } from '@/features/inventory-browser';
import { GRAPH_LIMITS, type GraphExplorer } from '@/features/inventory-graph';

import {
  filterPatch,
  pagingPatch,
  type InventorySearchPatch,
  type WorkspaceTab,
} from './inventoryView';

export interface WorkspaceActionsInput {
  readonly onSearchChange: (patch: InventorySearchPatch, options: { readonly replace: boolean }) => void;
  readonly explorer: Pick<GraphExplorer, 'graph' | 'refresh' | 'showEntities'>;
  readonly browser: Pick<GraphBrowserView, 'acknowledgeRevision'>;
  readonly invalidateGraph: () => void;
  /** Fill the Ask composer with a question about the named entity, and open Ask. */
  readonly askAbout: (entityName: string) => void;
}

export interface WorkspaceActions {
  readonly setTab: (tab: WorkspaceTab) => void;
  readonly search: (query: string) => void;
  readonly refresh: () => void;
  readonly setFilter: (filter: GraphFilter) => void;
  readonly setPaging: (paging: GraphPaging) => void;
  readonly restartList: () => void;
  readonly select: (id: string) => void;
  readonly setBounds: (bounds: { readonly depth: number; readonly limit: number }) => void;
  readonly rowActions: EntityRowActions;
  readonly canvas: {
    readonly onSelect: (id: string | null) => void;
    readonly onAsk: (id: string) => void;
    readonly onOpenInList: (id: string) => void;
  };
  /** A citation clicked in Ask: select the entity where the user is looking. */
  readonly openCited: (id: string, tab: WorkspaceTab | null) => void;
}

export function workspaceActions(input: WorkspaceActionsInput): WorkspaceActions {
  const { onSearchChange, explorer } = input;
  const push = (patch: InventorySearchPatch) => {
    onSearchChange(patch, { replace: false });
  };
  const select = (id: string) => {
    onSearchChange({ entity: id }, { replace: true });
  };
  const nameOf = (id: string) => explorer.graph.nodes.find((node) => node.id === id)?.name ?? id;

  return {
    setTab: (tab) => {
      push({ tab });
    },
    // A new search starts the canvas from its hits, not from an old seed.
    search: (query) => {
      push({ q: query, seed: '', page: '' });
    },
    refresh: () => {
      input.invalidateGraph();
      explorer.refresh();
    },
    setFilter: (filter) => {
      push(filterPatch(filter));
    },
    setPaging: (paging) => {
      push(pagingPatch(paging));
    },
    restartList: () => {
      input.browser.acknowledgeRevision();
      input.invalidateGraph();
      push({ page: '' });
    },
    select,
    setBounds: ({ depth, limit }) => {
      push({ depth: depth === 1 ? '' : String(depth), limit: limit === GRAPH_LIMITS[0] ? '' : String(limit) });
    },
    rowActions: {
      onAsk: (entity: InventoryEntity) => {
        input.askAbout(entity.name);
      },
      onOpenInGraph: (entity: InventoryEntity) => {
        push({ tab: 'graph', seed: entity.id, entity: entity.id });
      },
    },
    canvas: {
      onSelect: (id) => {
        onSearchChange({ entity: id ?? '' }, { replace: true });
      },
      onAsk: (id) => {
        input.askAbout(nameOf(id));
      },
      onOpenInList: (id) => {
        push({ tab: 'entities', entity: id });
      },
    },
    openCited: (id, tab) => {
      if (tab === 'entities') {
        select(id);
        return;
      }
      if (tab === 'graph') {
        select(id);
        // Not on the canvas yet: bring it in, ringed, beside what is there.
        if (!explorer.graph.nodes.some((node) => node.id === id)) explorer.showEntities([id]);
        return;
      }
      push({ tab: 'graph', seed: id, entity: id });
    },
  };
}
