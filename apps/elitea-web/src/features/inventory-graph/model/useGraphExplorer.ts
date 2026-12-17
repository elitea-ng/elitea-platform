/**
 * The explored graph and every way it grows (#3972).
 *
 * WHERE IT STARTS — the ORIGIN, which the workspace keeps in the URL:
 *
 *   a seed entity (`seed`)  → `get_subgraph({seeds: [id], depth})`
 *   a search (`q`)          → `get_subgraph({query, depth})`
 *   neither                 → the most connected entities: a `search_graph`
 *                             sorted by degree, then `get_subgraph` from them,
 *                             so a non-empty graph never opens on a blank
 *                             canvas
 *
 * HOW IT GROWS: expanding a node (`get_subgraph` from it, +1/+2/+3 hops) and
 * an Ask answer (`get_entities_by_ids` of its `entities`) MERGE into what is
 * there (`mergeGraph`). Every read is bounded by the user's limit, and so is
 * the merge.
 *
 * IT SURVIVES A RELOAD in session storage: the node ids, keyed by the toolkit
 * and filed under the origin they grew from. A reload with the same origin
 * restores the explored set (`get_entities_by_ids`); another origin starts
 * again. Only ids are kept — the graph itself is read again, so a reload
 * never shows a stale entity.
 *
 * THE LATEST READ WINS. Each read takes a number; an answer to a read that
 * was overtaken is dropped, so a slow seed cannot land on top of the
 * expansion the user made after it.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import {
  INVENTORY_FAMILY,
  inventoryDocuments,
  runInventoryTool,
  type InventorySubgraph,
  type InventoryTarget,
} from '@/entities/inventory';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { serverErrorOf } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { createStorage } from '@/shared/lib/storage';

import {
  EMPTY_EXPLORED_GRAPH,
  mergeGraph,
  withoutHighlight,
  withoutNode,
  type ExploredGraph,
} from '../lib/exploredGraph';

/** Where the canvas starts. */
export interface GraphOrigin {
  readonly seed: string;
  readonly query: string;
  readonly depth: number;
  readonly limit: number;
}

/** What a walk is narrowed to (the inspector's Filters tab). Empty lists mean "all". */
export interface GraphScope {
  readonly layers: readonly string[];
  readonly types: readonly string[];
  readonly relations: readonly string[];
  readonly source: string;
}

export const EMPTY_GRAPH_SCOPE: GraphScope = { layers: [], types: [], relations: [], source: '' };

/** How many of the most connected entities seed the overview. */
const OVERVIEW_SEEDS = 20;

/** How long a highlight lasts before it fades. */
const HIGHLIGHT_MS = 3000;

/** What the canvas should bring into view: these ids, once per `nonce`. */
export interface GraphFocus {
  readonly ids: readonly string[];
  readonly nonce: number;
}

export interface GraphExplorer {
  readonly graph: ExploredGraph;
  readonly pending: boolean;
  readonly error: string | null;
  /** How long the last read took, or null. */
  readonly lastMs: number | null;
  readonly focus: GraphFocus | null;
  readonly scope: GraphScope;
  readonly setScope: (scope: GraphScope) => void;
  /** Merge the neighbourhood of `id`, `depth` hops out. */
  readonly expand: (id: string, depth: number) => void;
  /** Merge an answer's entities and ring them. */
  readonly showEntities: (ids: readonly string[]) => void;
  readonly hide: (id: string) => void;
  readonly clear: () => void;
  /** Forget the explored set and read the origin again (after "Graph updated"). */
  readonly refresh: () => void;
}

interface Stored {
  readonly origin: string;
  readonly ids: readonly string[];
}

function readStored(raw: unknown): Stored | undefined {
  if (typeof raw !== 'object' || raw === null) return undefined;
  const record = raw as Record<string, unknown>;
  const ids = record['ids'];
  if (typeof record['origin'] !== 'string' || !Array.isArray(ids)) return undefined;
  return { origin: record['origin'], ids: ids.filter((id): id is string => typeof id === 'string') };
}

/** The walk's filter arguments, each only when set. */
function scopeParams(scope: GraphScope): Record<string, unknown> {
  return {
    ...(scope.types.length === 0 ? {} : { entity_types: scope.types.join(',') }),
    ...(scope.layers.length === 0 ? {} : { layers: scope.layers.join(',') }),
    ...(scope.relations.length === 0 ? {} : { relation_types: scope.relations.join(',') }),
    ...(scope.source === '' ? {} : { source_toolkit: scope.source }),
  };
}

function readGraph(target: InventoryTarget, tool: string, params: Record<string, unknown>): Promise<InventorySubgraph> {
  return runInventoryTool(target, INVENTORY_FAMILY, tool, { ...params, output_format: 'json' }).then((run) =>
    inventoryDocuments.subgraph(run.document),
  );
}

/** The origin's read: a seed, a search, or the overview. */
async function originSubgraph(
  target: InventoryTarget,
  origin: GraphOrigin,
  scope: GraphScope,
): Promise<InventorySubgraph> {
  const bound = { depth: origin.depth, max_nodes: origin.limit, ...scopeParams(scope) };
  if (origin.seed !== '') return readGraph(target, 'get_subgraph', { seeds: [origin.seed], ...bound });
  if (origin.query.trim() !== '') return readGraph(target, 'get_subgraph', { query: origin.query.trim(), ...bound });
  const top = await runInventoryTool(target, INVENTORY_FAMILY, 'search_graph', {
    query: '',
    top_k: OVERVIEW_SEEDS,
    sort: 'degree',
    show_all_edges: false,
    output_format: 'json',
  });
  const seeds = inventoryDocuments.entities(top.document).map((entity) => entity.id);
  if (seeds.length === 0) return inventoryDocuments.subgraph(undefined);
  return readGraph(target, 'get_subgraph', { seeds, ...bound });
}

/**
 * The sentence for a failed read: the server's or the provider's own, never
 * the client's `eliteaFetch: 400 from …` diagnostic, which is a URL.
 */
function messageOf(reason: unknown): string {
  const sentence = serverErrorOf(reason);
  if (sentence !== undefined) return sentence;
  if (reason instanceof Error && !(reason instanceof EliteaApiError)) return reason.message;
  return t('inventory.canvas.readFailed', 'The graph could not be read.');
}

export function useGraphExplorer(
  target: InventoryTarget,
  origin: GraphOrigin,
  options: { readonly enabled: boolean },
): GraphExplorer {
  const [graph, setGraph] = useState<ExploredGraph>(EMPTY_EXPLORED_GRAPH);
  const [pending, setPending] = useState(options.enabled);
  const [error, setError] = useState<string | null>(null);
  const [lastMs, setLastMs] = useState<number | null>(null);
  const [focus, setFocus] = useState<GraphFocus | null>(null);
  const [scope, setScope] = useState<GraphScope>(EMPTY_GRAPH_SCOPE);
  const requestRef = useRef(0);
  const storage = useMemo(() => createStorage('session'), []);
  const storageKey = `inventory.graph.${target.projectId}.${target.toolkitId}`;
  const openKey = JSON.stringify([origin.seed, origin.query, origin.depth, origin.limit, scope]);

  /** Run one read; apply its answer unless a later read overtook it. */
  const load = useCallback(
    (read: () => Promise<InventorySubgraph>, apply: (current: ExploredGraph, answer: InventorySubgraph) => ExploredGraph) => {
      requestRef.current += 1;
      const id = requestRef.current;
      const started = performance.now();
      setPending(true);
      setError(null);
      read()
        .then((answer) => {
          if (id !== requestRef.current) return;
          setPending(false);
          setLastMs(Math.round(performance.now() - started));
          if (answer.error !== '') {
            setError(answer.error);
            return;
          }
          setGraph((current) => apply(current, answer));
          setFocus({ ids: answer.nodes.map((node) => node.id), nonce: id });
        })
        .catch((reason: unknown) => {
          if (id !== requestRef.current) return;
          setPending(false);
          setError(messageOf(reason));
        });
    },
    [],
  );

  const open = useCallback(
    (fromStorage: boolean) => {
      const stored = fromStorage ? storage.getJSON(storageKey, readStored) : null;
      if (stored !== null && stored !== undefined && stored.origin === openKey && stored.ids.length > 0) {
        load(
          () =>
            readGraph(target, 'get_entities_by_ids', {
              entity_ids: stored.ids,
              include_edges: true,
              include_bridging: false,
              max_nodes: origin.limit,
            }),
          (current, answer) => mergeGraph(current, answer, { limit: origin.limit, replace: true }),
        );
        return;
      }
      load(
        () => originSubgraph(target, origin, scope),
        (current, answer) => mergeGraph(current, answer, { limit: origin.limit, replace: true }),
      );
    },
    [load, storage, storageKey, openKey, target, origin, scope],
  );

  // Open the origin whenever it (or the scope) changes. `open` changes with
  // them; `openKey` is the one value that says the origin really moved.
  const openRef = useRef(open);
  openRef.current = open;
  useEffect(() => {
    if (options.enabled) openRef.current(true);
  }, [options.enabled, openKey]);

  // Keep the explored ids for a reload, filed under the origin they grew from.
  useEffect(() => {
    if (graph.nodes.length === 0) return;
    storage.setJSON(storageKey, { origin: openKey, ids: graph.nodes.map((node) => node.id) });
  }, [graph.nodes, storage, storageKey, openKey]);

  // The ring fades after a few seconds (and on the next merge, which replaces it).
  useEffect(() => {
    if (graph.highlighted.size === 0) return undefined;
    const timer = setTimeout(() => {
      setGraph(withoutHighlight);
    }, HIGHLIGHT_MS);
    return () => {
      clearTimeout(timer);
    };
  }, [graph.highlighted]);

  const expand = useCallback(
    (id: string, depth: number) => {
      load(
        () => readGraph(target, 'get_subgraph', { seeds: [id], depth, max_nodes: origin.limit, ...scopeParams(scope) }),
        (current, answer) => mergeGraph(current, answer, { limit: origin.limit, replace: false }),
      );
    },
    [load, target, origin.limit, scope],
  );

  const showEntities = useCallback(
    (ids: readonly string[]) => {
      if (ids.length === 0) return;
      load(
        () =>
          readGraph(target, 'get_entities_by_ids', {
            entity_ids: ids,
            include_edges: true,
            include_bridging: true,
            max_nodes: origin.limit,
          }),
        (current, answer) => mergeGraph(current, answer, { limit: origin.limit, replace: false, highlight: ids }),
      );
    },
    [load, target, origin.limit],
  );

  const hide = useCallback((id: string) => {
    setGraph((current) => withoutNode(current, id));
  }, []);

  const clear = useCallback(() => {
    requestRef.current += 1;
    storage.remove(storageKey);
    setGraph(EMPTY_EXPLORED_GRAPH);
    setPending(false);
    setError(null);
  }, [storage, storageKey]);

  const refresh = useCallback(() => {
    storage.remove(storageKey);
    open(false);
  }, [storage, storageKey, open]);

  return { graph, pending, error, lastMs, focus, scope, setScope, expand, showEntities, hide, clear, refresh };
}
