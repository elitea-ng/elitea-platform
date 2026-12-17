/**
 * The explored graph: what the canvas holds, built up from seeds, expansions
 * and answers (#3972).
 *
 * A MERGE, NOT A REPLACEMENT, except for a new seed. Expanding a node and
 * showing an answer ADD to what the user already sees, so a node arrives at
 * most once (by id) and an edge at most once (by source, relation and
 * target); a node that arrived in this merge is highlighted.
 *
 * THE LIMIT IS THE USER'S, AND IT HOLDS. The canvas never holds more than the
 * chosen limit (500 by default, 2,000 at most): a merge that would pass it
 * adds what fits and says "limit reached", rather than growing the canvas
 * until the browser stalls. The server's own cut (`truncated`) is reported
 * apart: one says "you asked for more than your limit", the other "the
 * neighbourhood was larger than the query's bound".
 *
 * Pure, so every rule above is a unit test and not a canvas test.
 */
import type { InventoryEntity, InventorySubgraph } from '@/entities/inventory';

type InventoryEdge = InventorySubgraph['edges'][number];

type GraphEdge = InventorySubgraph['edges'][number];

/** What the canvas holds. */
export interface ExploredGraph {
  readonly nodes: readonly InventoryEntity[];
  readonly edges: readonly GraphEdge[];
  /** Nodes to ring: the ones the last merge added, or the ones an answer cited. */
  readonly highlighted: ReadonlySet<string>;
  /** The server cut its last answer at the node bound. */
  readonly truncated: boolean;
  /** The last merge had more than the limit left room for. */
  readonly limitReached: boolean;
  /** The graph revision the canvas was read at, or null. */
  readonly revision: number | null;
  /** A later read reported another revision: the canvas mixes two graphs. */
  readonly revisionChanged: boolean;
}

export const EMPTY_EXPLORED_GRAPH: ExploredGraph = {
  nodes: [],
  edges: [],
  highlighted: new Set(),
  truncated: false,
  limitReached: false,
  revision: null,
  revisionChanged: false,
};

/** The limits the user can choose; the first is the default. */
export const GRAPH_LIMITS: readonly number[] = [500, 1000, 2000];

/** One edge's identity: the same relation between the same two nodes is one edge. */
export function edgeKey(edge: GraphEdge): string {
  return `${edge.source}\u0000${edge.type}\u0000${edge.target}`;
}

export interface MergeOptions {
  /** The most nodes the canvas may hold. */
  readonly limit: number;
  /** Start from nothing: a new seed, not an expansion. */
  readonly replace: boolean;
  /** Ring these instead of the newly added nodes (an answer's entities). */
  readonly highlight?: readonly string[];
}

/** The nodes after adding `incoming`, up to `limit`; which were added; whether any did not fit. */
function addNodes(
  current: readonly InventoryEntity[],
  incoming: readonly InventoryEntity[],
  limit: number,
): { readonly nodes: InventoryEntity[]; readonly ids: Set<string>; readonly added: string[]; readonly limitReached: boolean } {
  const nodes = [...current];
  const ids = new Set(nodes.map((node) => node.id));
  const added: string[] = [];
  let limitReached = false;
  for (const node of incoming) {
    if (ids.has(node.id)) continue;
    if (nodes.length >= limit) {
      limitReached = true;
      continue;
    }
    nodes.push(node);
    ids.add(node.id);
    added.push(node.id);
  }
  return { nodes, ids, added, limitReached };
}

/** The edges after adding `incoming`: no duplicate, none to a node not on the canvas. */
function addEdges(
  current: readonly InventoryEdge[],
  incoming: readonly InventoryEdge[],
  ids: ReadonlySet<string>,
): InventoryEdge[] {
  const edges = [...current];
  const keys = new Set(edges.map(edgeKey));
  for (const edge of incoming) {
    const key = edgeKey(edge);
    if (keys.has(key) || !ids.has(edge.source) || !ids.has(edge.target)) continue;
    edges.push(edge);
    keys.add(key);
  }
  return edges;
}

/** Whether an expansion read a different graph revision than the canvas holds. */
function revisionMoved(base: ExploredGraph, answer: InventorySubgraph): boolean {
  if (base.revisionChanged) return true;
  return base.revision !== null && answer.revision !== null && answer.revision !== base.revision;
}

/** Add `answer` to `graph`, by the rules above. */
export function mergeGraph(graph: ExploredGraph, answer: InventorySubgraph, options: MergeOptions): ExploredGraph {
  const base = options.replace ? EMPTY_EXPLORED_GRAPH : graph;
  const { nodes, ids, added, limitReached } = addNodes(base.nodes, answer.nodes, options.limit);
  const edges = addEdges(base.edges, answer.edges, ids);
  const ringed = options.highlight ?? (options.replace ? [] : added);
  return {
    nodes,
    edges,
    highlighted: new Set(ringed.filter((id) => ids.has(id))),
    truncated: answer.truncated,
    limitReached,
    revision: options.replace ? answer.revision : (base.revision ?? answer.revision),
    revisionChanged: !options.replace && revisionMoved(base, answer),
  };
}

/** The graph without one node and its edges ("Hide node"). */
export function withoutNode(graph: ExploredGraph, id: string): ExploredGraph {
  const highlighted = new Set(graph.highlighted);
  highlighted.delete(id);
  return {
    ...graph,
    nodes: graph.nodes.filter((node) => node.id !== id),
    edges: graph.edges.filter((edge) => edge.source !== id && edge.target !== id),
    highlighted,
  };
}

/** The graph with no ring: the highlight fades after a while, or on the next interaction. */
export function withoutHighlight(graph: ExploredGraph): ExploredGraph {
  return graph.highlighted.size === 0 ? graph : { ...graph, highlighted: new Set() };
}

/** Clamp a requested limit to what the engine serves. */
export function clampLimit(limit: number): number {
  if (!Number.isFinite(limit)) return GRAPH_LIMITS[0] ?? 500;
  return Math.min(2000, Math.max(1, Math.trunc(limit)));
}
