/**
 * Which of four tools answers a filter, and with which arguments.
 *
 * `toolForFilter` is the whole browser in one function, and every branch of it
 * fails as an EMPTY LIST rather than as an error. Send a type filter to
 * `search_graph` with no `entity_type` and the provider answers the whole graph;
 * send an empty query to nothing at all and the screen opens on a blank list
 * with no way to see what is there. Worse, filtering a fetched page in the
 * browser instead of naming the argument narrows only the first `top_k` rows
 * and reports the result as the whole graph — "there are three classes" on a
 * graph with three hundred.
 *
 * The empty-string guards matter too: the provider's merge takes a tool
 * argument over a configured one only when it is TRUTHY, so an empty
 * `source_toolkit` sent anyway invites a reader to believe it clears a
 * configured value.
 *
 * PAGING (#3971). The list used to read one capped page of 200 rows and call
 * it the graph. Each read now carries the page's `offset` and size, and the
 * engine's `total` says how many matched — the "1–50 of 1,234" the list
 * shows. Against the old code the offset and total tests fail: it sent no
 * offset and reported no total.
 */
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, waitFor } from '@testing-library/react';

import type { InventoryTarget } from '@/entities/inventory';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderHookWithProviders } from '../__tests__/testUtils';
import { EMPTY_GRAPH_FILTER, toolForFilter, useGraphBrowser, type GraphFilter, type GraphPaging } from './useGraphBrowser';

const FIRST: GraphPaging = { page: 1, size: 50 };

const BASE = 'http://elitea.test/api/v2';
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;

const TARGET: InventoryTarget = { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', settings: { bucket: 'graphs' } };

const HIT = {
  id: 'code:checkout-service',
  name: 'CheckoutService',
  type: 'class',
  layer: 'application',
  source_toolkit: 'code',
  file_path: 'src/checkout/service.py',
};

interface Invoke {
  readonly tool: string;
  readonly parameters: Record<string, unknown>;
}

function serveGraph(document: unknown, failWith?: string): Invoke[] {
  const invokes: Invoke[] = [];
  server.use(
    http.post(INVOKE_ROUTE, async ({ params, request }) => {
      const body = (await request.json()) as { parameters: Record<string, unknown> };
      invokes.push({ tool: String(params['tool']), parameters: body.parameters });
      return HttpResponse.json({ invocation_id: 'inv-1', status: 'Started' });
    }),
    http.get(INVOCATION_ROUTE, () => {
      const data = failWith ?? JSON.stringify(document);
      const result = JSON.stringify([
        { object_type: 'message', result_target: 'response', data },
      ]);
      return HttpResponse.json(
        failWith === undefined ? { status: 'Completed', result } : { status: 'Error', result },
      );
    }),
  );
  return invokes;
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('toolForFilter', () => {
  it('reads an empty filter as EVERYTHING, which the provider matcher agrees with', () => {
    // A screen that refused to read without a filter would open on nothing.
    expect(toolForFilter(EMPTY_GRAPH_FILTER, FIRST)).toEqual({
      tool: 'search_graph',
      params: { query: '', top_k: 50, offset: 0, show_all_edges: false },
    });
  });

  it('never asks search_graph for the whole edge set the list throws away', () => {
    // The engine defaults `show_all_edges` to true in JSON mode, so a read
    // that does not say false downloads every edge in the graph (#3969).
    for (const filter of [
      EMPTY_GRAPH_FILTER,
      { ...EMPTY_GRAPH_FILTER, query: 'checkout' },
      { ...EMPTY_GRAPH_FILTER, query: 'checkout', entityType: 'class', layer: 'application' },
    ]) {
      const { tool, params } = toolForFilter(filter, FIRST);
      expect(tool).toBe('search_graph');
      expect(params['show_all_edges']).toBe(false);
    }
  });

  it('sends a query to search_graph, trimmed, with every facet beside it', () => {
    expect(
      toolForFilter(
        { query: '  checkout  ', entityType: 'class', layer: 'application', sourceToolkit: 'code', sort: '' },
        FIRST,
      ),
    ).toEqual({
      tool: 'search_graph',
      params: {
        query: 'checkout',
        top_k: 50,
        offset: 0,
        show_all_edges: false,
        entity_type: 'class',
        layer: 'application',
        source_toolkit: 'code',
      },
    });
  });

  it('sends a type AND a layer to search_graph, which applies both, not a listing that drops one', () => {
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, entityType: 'class', layer: 'code', sourceToolkit: 'repo' }, FIRST)).toEqual({
      tool: 'search_graph',
      params: {
        query: '',
        top_k: 50,
        offset: 0,
        show_all_edges: false,
        entity_type: 'class',
        layer: 'code',
        source_toolkit: 'repo',
      },
    });
  });

  it('omits an unset facet rather than sending an empty string', () => {
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, query: 'checkout' }, FIRST).params).toEqual({
      query: 'checkout',
      top_k: 50,
        offset: 0,
      show_all_edges: false,
    });
  });

  it('reads whitespace as no query at all', () => {
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, query: '   ' }, FIRST).tool).toBe('search_graph');
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, query: '   ', entityType: 'class' }, FIRST).tool).toBe(
      'list_entities_by_type',
    );
  });

  it('lists by type when only a type is chosen', () => {
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, entityType: 'class' }, FIRST)).toEqual({
      tool: 'list_entities_by_type',
      params: { entity_type: 'class', limit: 50, offset: 0 },
    });
    expect(
      toolForFilter({ ...EMPTY_GRAPH_FILTER, entityType: 'class', sourceToolkit: 'code' }, FIRST).params,
    ).toEqual({ entity_type: 'class', limit: 50, offset: 0, source_toolkit: 'code' });
  });

  it('lists by layer when a layer is chosen and no type is', () => {
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, layer: 'application' }, FIRST)).toEqual({
      tool: 'list_entities_by_layer',
      params: { layer: 'application', limit: 50, offset: 0 },
    });
    expect(
      toolForFilter({ ...EMPTY_GRAPH_FILTER, layer: 'application', sourceToolkit: 'code' }, FIRST).params,
    ).toEqual({ layer: 'application', limit: 50, offset: 0, source_toolkit: 'code' });
  });

  it('lists by source when a source is the only filter', () => {
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, sourceToolkit: 'code' }, FIRST)).toEqual({
      tool: 'list_entities_by_source',
      params: { source_toolkit: 'code', limit: 50, offset: 0 },
    });
  });

  it('still runs ONE read for a type and a layer: search_graph, not a merge of two listings', () => {
    // Calling two listings and merging would double the load for one list,
    // and they disagree about ordering, so the merge would have no order.
    expect(
      toolForFilter({ ...EMPTY_GRAPH_FILTER, entityType: 'class', layer: 'application' }, FIRST).tool,
    ).toBe('search_graph');
  });
});

describe('toolForFilter paging (issue 3971)', () => {
  it('sends the page as an offset and the page size as the cap', () => {
    const page3: GraphPaging = { page: 3, size: 25 };
    expect(toolForFilter(EMPTY_GRAPH_FILTER, page3).params).toMatchObject({ top_k: 25, offset: 50 });
    expect(toolForFilter({ ...EMPTY_GRAPH_FILTER, entityType: 'class' }, page3).params).toMatchObject({
      limit: 25,
      offset: 50,
    });
  });

  it('never sends a negative offset for a page below 1', () => {
    expect(toolForFilter(EMPTY_GRAPH_FILTER, { page: 0, size: 25 }).params['offset']).toBe(0);
  });

  it('sends the sort only when one is chosen', () => {
    const byDegree: GraphFilter = { ...EMPTY_GRAPH_FILTER, layer: 'code', sort: 'degree' };
    expect(toolForFilter(byDegree, FIRST).params['sort']).toBe('degree');
    expect(toolForFilter({ ...byDegree, sort: '' }, FIRST).params).not.toHaveProperty('sort');
  });
});

describe('useGraphBrowser', () => {
  it('reports the total the engine counted, not the rows on the page', async () => {
    const invokes = serveGraph({ entities: [HIT], total: 1234, offset: 50, limit: 50, revision: 4 });
    const { result } = renderHookWithProviders(() =>
      useGraphBrowser(TARGET, { ...EMPTY_GRAPH_FILTER, entityType: 'class' }, { page: 2, size: 50 }),
    );
    await waitFor(() => {
      expect(result.current.total).toBe(1234);
    });
    expect(invokes[0]?.parameters).toMatchObject({ entity_type: 'class', limit: 50, offset: 50 });
  });

  it('reports no total when the engine did not count one', async () => {
    serveGraph({ entities: [HIT] });
    const { result } = renderHookWithProviders(() =>
      useGraphBrowser(TARGET, { ...EMPTY_GRAPH_FILTER, entityType: 'class' }, FIRST),
    );
    await waitFor(() => {
      expect(result.current.entities).toHaveLength(1);
    });
    expect(result.current.total).toBeNull();
  });

  it('says "Graph updated" when a later page reads a newer revision, and forgets it on acknowledge', async () => {
    let revision = 4;
    server.use(
      http.post(INVOKE_ROUTE, () => HttpResponse.json({ invocation_id: 'inv-r', status: 'Started' })),
      http.get(INVOCATION_ROUTE, () =>
        HttpResponse.json({
          status: 'Completed',
          result: JSON.stringify([
            {
              object_type: 'message',
              result_target: 'response',
              data: JSON.stringify({ entities: [HIT], total: 120, revision }),
            },
          ]),
        }),
      ),
    );
    const filter: GraphFilter = { ...EMPTY_GRAPH_FILTER, entityType: 'class' };
    const { result, rerender } = renderHookWithProviders(
      ({ paging }: { paging: GraphPaging }) => useGraphBrowser(TARGET, filter, paging),
      undefined,
      { initialProps: { paging: FIRST } },
    );
    await waitFor(() => {
      expect(result.current.total).toBe(120);
    });
    expect(result.current.revisionChanged).toBe(false);

    revision = 5;
    rerender({ paging: { page: 2, size: 50 } });
    await waitFor(() => {
      expect(result.current.revisionChanged).toBe(true);
    });

    act(() => {
      result.current.acknowledgeRevision();
    });
    await waitFor(() => {
      expect(result.current.revisionChanged).toBe(false);
    });
  });

  it('reads the rows a search answered and reports which tool answered', async () => {
    const invokes = serveGraph({ query: 'checkout', results: [HIT], total: 1 });
    const { result } = renderHookWithProviders(() =>
      useGraphBrowser(TARGET, { ...EMPTY_GRAPH_FILTER, query: 'checkout' }, FIRST),
    );

    await waitFor(() => {
      expect(result.current.entities).toHaveLength(1);
    });
    expect(result.current.tool).toBe('search_graph');
    expect(result.current.entities[0]).toMatchObject({
      id: 'code:checkout-service',
      name: 'CheckoutService',
      filePath: 'src/checkout/service.py',
    });
    expect(invokes[0]?.tool).toBe('search_graph');
    expect(invokes[0]?.parameters).toMatchObject({ query: 'checkout', output_format: 'json' });
  });

  it('reads a listing document, whose rows sit under a different key', async () => {
    serveGraph({ entities: [HIT], total: 1 });
    const { result } = renderHookWithProviders(() =>
      useGraphBrowser(TARGET, { ...EMPTY_GRAPH_FILTER, entityType: 'class' }, FIRST),
    );
    await waitFor(() => {
      expect(result.current.entities).toHaveLength(1);
    });
    expect(result.current.tool).toBe('list_entities_by_type');
  });

  it('reports the provider own sentence for a refusal', async () => {
    serveGraph(undefined, 'No graph has been built for bucket graphs.');
    const { result } = renderHookWithProviders(() => useGraphBrowser(TARGET, EMPTY_GRAPH_FILTER, FIRST));
    await waitFor(() => {
      expect(result.current.error).toBe('No graph has been built for bucket graphs.');
    });
    expect(result.current.entities).toEqual([]);
  });

  it('is NOT pending while the tab is off screen', async () => {
    // A disabled query stays `isPending` for ever in react-query; reporting it
    // as pending would leave a permanent "Reading the graph…" on a hidden tab.
    const invokes = serveGraph({ results: [] });
    const { result } = renderHookWithProviders(() =>
      useGraphBrowser(TARGET, EMPTY_GRAPH_FILTER, FIRST, { enabled: false }),
    );
    await waitFor(() => {
      expect(result.current.isPending).toBe(false);
    });
    expect(invokes).toEqual([]);
    expect(result.current.entities).toEqual([]);
  });
});
