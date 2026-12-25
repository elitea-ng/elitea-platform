/**
 * Exploring the graph (#3972): what the canvas reads, and how it grows.
 *
 *  - It opens from the URL's origin: a seed entity walks `get_subgraph` from
 *    it; a search walks from the search's hits; with neither, the overview
 *    walks from the most-connected entities (an empty `get_subgraph` query
 *    is an error in the engine, so it is never sent).
 *  - Every read is bounded by the depth and the node limit.
 *  - An expansion adds to the canvas; a newer read wins over an older one
 *    that answers late.
 *  - An Ask answer's entities are brought in with `get_entities_by_ids`
 *    and ringed.
 *  - A reload restores the explored nodes from session storage — only for
 *    the same origin.
 *
 * Against the old code every test fails: there was no canvas and no
 * explorer.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, waitFor } from '@testing-library/react';

import type { InventoryTarget } from '@/entities/inventory';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../__tests__/testUtils';
import { useGraphExplorer, type GraphOrigin } from './useGraphExplorer';

const BASE = 'http://elitea.test/api/v2';
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;

const TARGET: InventoryTarget = { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings: { bucket: 'graphs' } };
const ORIGIN: GraphOrigin = { seed: '', query: '', depth: 1, limit: 500 };

function entity(id: string): Record<string, unknown> {
  return { id, name: id.toUpperCase(), type: 'class', layer: 'code', source_toolkit: 'code' };
}

function subgraph(ids: readonly string[], edges: readonly [string, string][] = [], revision = 1): Record<string, unknown> {
  return {
    nodes: ids.map(entity),
    edges: edges.map(([source, target]) => ({ source, target, type: 'calls' })),
    truncated: false,
    revision,
  };
}

interface Call {
  readonly tool: string;
  readonly parameters: Record<string, unknown>;
}

/** Serve each tool from `answer` (which may wait), recording every invoke in order. */
function serveTools(answer: (call: Call) => unknown): Call[] {
  const calls: Call[] = [];
  server.use(
    http.post(INVOKE_ROUTE, async ({ params, request }) => {
      const body = (await request.json()) as { parameters: Record<string, unknown> };
      calls.push({ tool: String(params['tool']), parameters: body.parameters });
      return HttpResponse.json({ invocation_id: `inv-${calls.length}`, status: 'Started' });
    }),
    http.get(INVOCATION_ROUTE, async ({ params }) => {
      const index = Number(String(params['invocationId']).slice(4)) - 1;
      const call = calls[index];
      const data = JSON.stringify(call === undefined ? {} : await answer(call));
      const result = JSON.stringify([{ object_type: 'message', result_target: 'response', data }]);
      return HttpResponse.json({ status: 'Completed', result });
    }),
  );
  return calls;
}

/** A promise the test resolves: an answer held back until the test says. */
function gate(): { readonly wait: Promise<void>; readonly open: () => void } {
  let open = () => {};
  const wait = new Promise<void>((resolve) => {
    open = resolve;
  });
  return { wait, open };
}

function ids(result: { current: { graph: { nodes: readonly { id: string }[] } } }): string[] {
  return result.current.graph.nodes.map((node) => node.id);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  window.sessionStorage.clear();
});
afterEach(() => {
  resetGeneratedClient();
});

describe('useGraphExplorer', () => {
  it('opens on the most-connected entities when there is no seed and no search', async () => {
    const calls = serveTools((call) =>
      call.tool === 'search_graph' ? { results: [entity('hub'), entity('b')] } : subgraph(['hub', 'b', 'c'], [['hub', 'c']]),
    );
    const { result } = renderHookWithProviders(() => useGraphExplorer(TARGET, ORIGIN, { enabled: true }));
    await waitFor(() => {
      expect(ids(result)).toEqual(['hub', 'b', 'c']);
    });
    expect(calls[0]).toMatchObject({ tool: 'search_graph', parameters: { query: '', sort: 'degree' } });
    expect(calls[1]).toMatchObject({
      tool: 'get_subgraph',
      parameters: { seeds: ['hub', 'b'], depth: 1, max_nodes: 500 },
    });
    expect(calls[1]?.parameters).not.toHaveProperty('query');
    expect(result.current.pending).toBe(false);
    expect(result.current.lastMs).not.toBeNull();
  });

  it('walks from a seed with the depth and limit it was given', async () => {
    const calls = serveTools(() => subgraph(['seed', 'n1']));
    const origin: GraphOrigin = { ...ORIGIN, seed: 'seed', depth: 2, limit: 1000 };
    const { result } = renderHookWithProviders(() => useGraphExplorer(TARGET, origin, { enabled: true }));
    await waitFor(() => {
      expect(ids(result)).toEqual(['seed', 'n1']);
    });
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ tool: 'get_subgraph', parameters: { seeds: ['seed'], depth: 2, max_nodes: 1000 } });
  });

  it('walks from a search, trimmed', async () => {
    const calls = serveTools(() => subgraph(['a']));
    const { result } = renderHookWithProviders(() =>
      useGraphExplorer(TARGET, { ...ORIGIN, query: '  checkout ' }, { enabled: true }),
    );
    await waitFor(() => {
      expect(ids(result)).toEqual(['a']);
    });
    expect(calls[0]?.parameters).toMatchObject({ query: 'checkout' });
  });

  it('reads nothing while the Graph tab is closed', async () => {
    const calls = serveTools(() => subgraph(['a']));
    const { result } = renderHookWithProviders(() => useGraphExplorer(TARGET, ORIGIN, { enabled: false }));
    await waitFor(() => {
      expect(result.current.pending).toBe(false);
    });
    expect(calls).toEqual([]);
  });

  it('expands a node, adding only what is new, and rings it', async () => {
    const calls = serveTools((call) => {
      const seeds = call.parameters['seeds'] as string[] | undefined;
      return seeds?.[0] === 'b' ? subgraph(['b', 'c'], [['b', 'c']]) : subgraph(['a', 'b'], [['a', 'b']]);
    });
    const { result } = renderHookWithProviders(() =>
      useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }),
    );
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'b']);
    });
    act(() => {
      result.current.expand('b', 2);
    });
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'b', 'c']);
    });
    expect(calls[1]?.parameters).toMatchObject({ seeds: ['b'], depth: 2 });
    expect([...result.current.graph.highlighted]).toEqual(['c']);
    expect(result.current.graph.edges).toHaveLength(2);
  });

  it('brings an answer entities in by id and rings them', async () => {
    const calls = serveTools((call) =>
      call.tool === 'get_entities_by_ids'
        ? { results: [{ entity: entity('x'), score: 1 }], edges: [{ source: 'a', target: 'x', relation_type: 'uses' }] }
        : subgraph(['a']),
    );
    const { result } = renderHookWithProviders(() =>
      useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }),
    );
    await waitFor(() => {
      expect(ids(result)).toEqual(['a']);
    });
    act(() => {
      result.current.showEntities(['x']);
    });
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'x']);
    });
    expect(calls[1]?.parameters).toMatchObject({ entity_ids: ['x'], include_edges: true, include_bridging: true });
    expect([...result.current.graph.highlighted]).toEqual(['x']);
    expect(result.current.graph.edges[0]).toMatchObject({ source: 'a', target: 'x', type: 'uses' });
  });

  it('hides a node and clears the canvas', async () => {
    serveTools(() => subgraph(['a', 'b'], [['a', 'b']]));
    const { result } = renderHookWithProviders(() =>
      useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }),
    );
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'b']);
    });
    act(() => {
      result.current.hide('b');
    });
    expect(ids(result)).toEqual(['a']);
    expect(result.current.graph.edges).toEqual([]);
    act(() => {
      result.current.clear();
    });
    expect(ids(result)).toEqual([]);
  });

  it('shows the provider sentence when the walk is refused', async () => {
    serveTools(() => ({ nodes: [], edges: [], error: 'No graph has been built for bucket graphs.' }));
    const { result } = renderHookWithProviders(() =>
      useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }),
    );
    await waitFor(() => {
      expect(result.current.error).toBe('No graph has been built for bucket graphs.');
    });
    expect(ids(result)).toEqual([]);
  });

  it('restores the explored nodes after a reload, for the same origin only', async () => {
    const calls = serveTools((call) =>
      call.tool === 'get_entities_by_ids'
        ? { results: [entity('a'), entity('b'), entity('c')].map((value) => ({ entity: value, score: 1 })), edges: [] }
        : subgraph(['a', 'b']),
    );
    const origin: GraphOrigin = { ...ORIGIN, seed: 'a' };
    const first = renderHookWithProviders(() => useGraphExplorer(TARGET, origin, { enabled: true }));
    await waitFor(() => {
      expect(ids(first.result)).toEqual(['a', 'b']);
    });
    first.unmount();

    const again = renderHookWithProviders(() => useGraphExplorer(TARGET, origin, { enabled: true }));
    await waitFor(() => {
      expect(ids(again.result)).toEqual(['a', 'b', 'c']);
    });
    expect(calls[1]).toMatchObject({
      tool: 'get_entities_by_ids',
      parameters: { entity_ids: ['a', 'b'], include_bridging: false },
    });
    again.unmount();

    // Another origin does not inherit what this one explored.
    renderHookWithProviders(() => useGraphExplorer(TARGET, { ...origin, seed: 'z' }, { enabled: true }));
    await waitFor(() => {
      expect(calls).toHaveLength(3);
    });
    expect(calls[2]).toMatchObject({ tool: 'get_subgraph', parameters: { seeds: ['z'] } });
  });

  it('sends the scope a walk is narrowed to', async () => {
    const calls = serveTools(() => subgraph(['a']));
    const { result } = renderHookWithProviders(() =>
      useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }),
    );
    await waitFor(() => {
      expect(calls).toHaveLength(1);
    });
    act(() => {
      result.current.setScope({ layers: ['code', 'data'], types: [], relations: ['calls'], source: 'repo' });
    });
    await waitFor(() => {
      expect(calls).toHaveLength(2);
    });
    expect(calls[1]?.parameters).toMatchObject({ layers: 'code,data', relation_types: 'calls', source_toolkit: 'repo' });
    expect(calls[1]?.parameters).not.toHaveProperty('entity_types');
  });
});

/**
 * Issue 3972 review: the order reads answer in, and which origin a stored
 * graph belongs to. Each of these failed on the first version, where every
 * read cancelled every earlier one and the ids were filed under the URL's
 * origin at the time of writing.
 */
describe('useGraphExplorer read order and origin', () => {
  it('keeps both of two quick expansions, whichever answers first', async () => {
    const held = gate();
    serveTools(async (call) => {
      const seed = (call.parameters['seeds'] as string[] | undefined)?.[0];
      if (seed === 'x') await held.wait;
      return subgraph([seed ?? 'a']);
    });
    const { result } = renderHookWithProviders(() => useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }));
    await waitFor(() => {
      expect(ids(result)).toEqual(['a']);
    });
    act(() => {
      result.current.expand('x', 1);
      result.current.expand('y', 1);
    });
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'y']);
    });
    expect(result.current.pending).toBe(true);
    held.open();
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'y', 'x']);
    });
    expect(result.current.pending).toBe(false);
  });

  it('keeps an answer merged while the origin was still being read', async () => {
    const held = gate();
    serveTools(async (call) => {
      if (call.tool === 'get_entities_by_ids') return { results: [{ entity: entity('cited'), score: 1 }], edges: [] };
      await held.wait;
      return subgraph(['a']);
    });
    const { result } = renderHookWithProviders(() => useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }));
    act(() => {
      result.current.showEntities(['cited']);
    });
    await waitFor(() => {
      expect(ids(result)).toEqual(['cited']);
    });
    held.open();
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'cited']);
    });
    expect([...result.current.graph.highlighted]).toEqual(['cited']);
  });

  it('reads a search made while the Graph tab was closed, not the old graph filed under it', async () => {
    const calls = serveTools((call) => {
      const seed = (call.parameters['seeds'] as string[] | undefined)?.[0];
      return seed === 'z' ? subgraph(['z']) : subgraph(['a', 'b']);
    });
    const { result, rerender } = renderHookWithProviders(
      ({ origin, enabled }: { origin: GraphOrigin; enabled: boolean }) => useGraphExplorer(TARGET, origin, { enabled }),
      undefined,
      { initialProps: { origin: { ...ORIGIN, seed: 'a' }, enabled: true } },
    );
    await waitFor(() => {
      expect(ids(result)).toEqual(['a', 'b']);
    });
    // Another tab: the seed changes while the canvas is not shown.
    rerender({ origin: { ...ORIGIN, seed: 'z' }, enabled: false });
    rerender({ origin: { ...ORIGIN, seed: 'z' }, enabled: true });
    await waitFor(() => {
      expect(ids(result)).toEqual(['z']);
    });
    expect(calls.map((call) => call.tool)).not.toContain('get_entities_by_ids');
  });

  it("leaves no graph of the old origin behind a new origin's failed read", async () => {
    serveTools((call) => {
      const seed = (call.parameters['seeds'] as string[] | undefined)?.[0];
      return seed === 'b' ? { nodes: [], edges: [], error: 'Refused.' } : subgraph(['a']);
    });
    const { result, rerender } = renderHookWithProviders(
      ({ origin }: { origin: GraphOrigin }) => useGraphExplorer(TARGET, origin, { enabled: true }),
      undefined,
      { initialProps: { origin: { ...ORIGIN, seed: 'a' } } },
    );
    await waitFor(() => {
      expect(ids(result)).toEqual(['a']);
    });
    rerender({ origin: { ...ORIGIN, seed: 'b' } });
    await waitFor(() => {
      expect(result.current.error).toBe('Refused.');
    });
    expect(ids(result)).toEqual([]);
  });

  it('keeps every relation it has seen as a filter choice, though a filtered walk returns fewer', async () => {
    serveTools((call) =>
      call.parameters['relation_types'] === 'uses'
        ? { ...subgraph(['a']), edges: [] }
        : { ...subgraph(['a', 'b', 'c']), edges: [
            { source: 'a', target: 'b', type: 'uses' },
            { source: 'a', target: 'c', type: 'calls' },
          ] },
    );
    const { result } = renderHookWithProviders(() => useGraphExplorer(TARGET, { ...ORIGIN, seed: 'a' }, { enabled: true }));
    await waitFor(() => {
      expect(result.current.relations).toEqual(['calls', 'uses']);
    });
    act(() => {
      result.current.setScope({ ...result.current.scope, relations: ['uses'] });
    });
    await waitFor(() => {
      expect(result.current.graph.edges).toEqual([]);
    });
    expect(result.current.relations).toEqual(['calls', 'uses']);
  });
});
