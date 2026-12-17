/**
 * Reading the engine's paging keys and subgraphs (#3971, #3972).
 *
 * A listing in JSON appends `total`, `offset`, `limit` and `revision`; a
 * missing key reads as unknown (null), never as 0 — "0 results" on a list
 * whose total the engine did not count would be a false statement.
 * `get_subgraph` answers `nodes` and `get_entities_by_ids` answers
 * `results` of `{entity, score}`; both read as one subgraph, and an edge is
 * kept only with both ends.
 */
import { describe, expect, it } from 'vitest';

import { readPage, readSubgraph } from './graphDocuments';

describe('readPage', () => {
  it('reads the paging keys', () => {
    expect(readPage({ total: 1234, offset: 50, limit: 50, revision: 7 })).toEqual({
      total: 1234,
      offset: 50,
      limit: 50,
      revision: 7,
    });
  });

  it('reads a key the engine left out as unknown, not zero', () => {
    expect(readPage({ total: 'many' })).toEqual({ total: null, offset: 0, limit: null, revision: null });
    expect(readPage(undefined).total).toBeNull();
  });
});

describe('readSubgraph', () => {
  it('reads a get_subgraph answer', () => {
    const graph = readSubgraph({
      nodes: [
        { id: 'a', name: 'A', type: 'class', layer: 'code', degree: 3 },
        { id: 'b', name: 'B', type: 'table', layer: 'data' },
        'not-a-node',
      ],
      edges: [
        { source: 'a', target: 'b', type: 'reads' },
        { source: 'a', target: '', type: 'broken' },
      ],
      truncated: true,
      reachable_total: 900,
      revision: 4,
    });
    expect(graph.nodes.map((node) => node.id)).toEqual(['a', 'b']);
    expect(graph.nodes[0]?.degree).toBe(3);
    expect(graph.edges).toEqual([{ source: 'a', target: 'b', type: 'reads' }]);
    expect(graph).toMatchObject({ truncated: true, reachableTotal: 900, revision: 4, error: '' });
  });

  it('reads a get_entities_by_ids answer, whose relation is relation_type', () => {
    const graph = readSubgraph({
      results: [{ entity: { id: 'x', name: 'X', type: 'class' }, score: 1 }],
      edges: [{ source: 'x', target: 'y', relation_type: 'calls' }],
    });
    expect(graph.nodes.map((node) => node.id)).toEqual(['x']);
    expect(graph.edges[0]?.type).toBe('calls');
  });

  it('carries the refusal an empty walk answers', () => {
    expect(readSubgraph({ nodes: [], edges: [], error: 'Provide a query or seeds.' }).error).toBe(
      'Provide a query or seeds.',
    );
    expect(readSubgraph(undefined)).toMatchObject({ nodes: [], edges: [], truncated: false, error: '' });
  });
});
