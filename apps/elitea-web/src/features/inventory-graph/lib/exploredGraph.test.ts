/**
 * The graph on the canvas, as an expansion grows it (#3972).
 *
 * The rules that keep it bounded and readable: a node is added once; an edge
 * only between two nodes on the canvas; nothing past the limit, and the
 * canvas SAYS the limit was reached rather than silently dropping; the nodes
 * an expansion added are ringed; and an expansion that read a newer graph
 * revision than the canvas holds says the canvas now mixes two versions.
 */
import { describe, expect, it } from 'vitest';

import type { InventoryEntity, InventorySubgraph } from '@/entities/inventory';

import {
  EMPTY_EXPLORED_GRAPH,
  clampLimit,
  edgeKey,
  mergeGraph,
  withoutHighlight,
  withoutNode,
} from './exploredGraph';

function node(id: string): InventoryEntity {
  return { id, name: id, type: 'class', layer: 'code', sourceToolkit: 'code', filePath: '' };
}

function answer(ids: readonly string[], edges: readonly [string, string][] = [], revision: number | null = 1): InventorySubgraph {
  return {
    nodes: ids.map(node),
    edges: edges.map(([source, target]) => ({ source, target, type: 'calls' })),
    truncated: false,
    reachableTotal: null,
    revision,
    error: '',
  };
}

describe('mergeGraph', () => {
  it('starts from the answer on a new seed, with nothing ringed', () => {
    const graph = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a', 'b'], [['a', 'b']]), { limit: 500, replace: true });
    expect(graph.nodes.map((entry) => entry.id)).toEqual(['a', 'b']);
    expect(graph.edges).toHaveLength(1);
    expect(graph.highlighted.size).toBe(0);
    expect(graph.revision).toBe(1);
  });

  it('adds an expansion once and rings only what it added', () => {
    const first = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a', 'b'], [['a', 'b']]), { limit: 500, replace: true });
    const grown = mergeGraph(first, answer(['b', 'c'], [['a', 'b'], ['b', 'c']]), { limit: 500, replace: false });
    expect(grown.nodes.map((entry) => entry.id)).toEqual(['a', 'b', 'c']);
    expect(grown.edges.map((edge) => `${edge.source}>${edge.target}`)).toEqual(['a>b', 'b>c']);
    expect(new Set(grown.edges.map(edgeKey)).size).toBe(2);
    expect([...grown.highlighted]).toEqual(['c']);
  });

  it('drops an edge to a node that is not on the canvas', () => {
    const graph = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a'], [['a', 'z']]), { limit: 500, replace: true });
    expect(graph.edges).toEqual([]);
  });

  it('stops at the limit and says so', () => {
    const graph = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a', 'b', 'c']), { limit: 2, replace: true });
    expect(graph.nodes).toHaveLength(2);
    expect(graph.limitReached).toBe(true);
  });

  it('rings the given ids instead of the added ones (an Ask answer)', () => {
    const first = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a']), { limit: 500, replace: true });
    const graph = mergeGraph(first, answer(['b', 'c']), { limit: 500, replace: false, highlight: ['a', 'b', 'missing'] });
    expect([...graph.highlighted].sort()).toEqual(['a', 'b']);
  });

  it('flags an expansion that read a newer revision, and keeps the flag', () => {
    const first = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a'], [], 1), { limit: 500, replace: true });
    const moved = mergeGraph(first, answer(['b'], [], 2), { limit: 500, replace: false });
    expect(moved.revisionChanged).toBe(true);
    const again = mergeGraph(moved, answer(['c'], [], 1), { limit: 500, replace: false });
    expect(again.revisionChanged).toBe(true);
    // A new seed starts over from what it read.
    expect(mergeGraph(again, answer(['d'], [], 2), { limit: 500, replace: true }).revisionChanged).toBe(false);
  });

  it('does not flag a revision the engine did not report', () => {
    const first = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a'], [], null), { limit: 500, replace: true });
    expect(mergeGraph(first, answer(['b'], [], 3), { limit: 500, replace: false }).revisionChanged).toBe(false);
  });
});

describe('withoutNode and withoutHighlight', () => {
  it('hides a node with its edges and its ring', () => {
    const graph = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a', 'b'], [['a', 'b']]), {
      limit: 500,
      replace: true,
      highlight: ['b'],
    });
    const hidden = withoutNode(graph, 'b');
    expect(hidden.nodes.map((entry) => entry.id)).toEqual(['a']);
    expect(hidden.edges).toEqual([]);
    expect(hidden.highlighted.size).toBe(0);
  });

  it('clears the ring, and returns the same graph when there is none', () => {
    const ringed = mergeGraph(EMPTY_EXPLORED_GRAPH, answer(['a']), { limit: 500, replace: true, highlight: ['a'] });
    expect(withoutHighlight(ringed).highlighted.size).toBe(0);
    expect(withoutHighlight(EMPTY_EXPLORED_GRAPH)).toBe(EMPTY_EXPLORED_GRAPH);
  });
});

describe('clampLimit', () => {
  it('keeps a limit within what the engine serves', () => {
    expect(clampLimit(5000)).toBe(2000);
    expect(clampLimit(0)).toBe(1);
    expect(clampLimit(750.9)).toBe(750);
    expect(clampLimit(Number.NaN)).toBe(500);
  });
});
