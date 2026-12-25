/**
 * Reading the Inventory toolkits a project holds, and one toolkit's settings.
 *
 * The toolkit IS the graph's address, so three failures here are total. Listing
 * `inventory_search` alongside `inventory` offers a workspace that can neither
 * read nor ingest, because the search family REFERENCES a graph it does not
 * own. Taking the row off the transport envelope rather than the body gives a
 * toolkit whose every field is undefined on a 200 (issue #132), which renders
 * as a toolkit with no sources and the default bucket. And a query left enabled
 * with an empty project or toolkit id fires at `/elitea_core/tool/prompt_lib//`
 * — a 404 that reads as a broken toolkit rather than as one not chosen yet.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import {
  fetchInventoryToolkit,
  fetchSourceToolkitNames,
  listInventoryToolkits,
  useInventoryToolkit,
  useInventoryToolkits,
  useSourceToolkitNames,
} from './inventoryToolkitApi';

const BASE = 'http://elitea.test/api/v2';
const TOOLKIT_ROUTE = `${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`;
const LIST_ROUTE = `${BASE}/elitea_core/tools/prompt_lib/:projectId`;

/** Serve one toolkit row per id, and report which ids were asked for. */
function serveToolkits(rows: Record<string, unknown>): string[] {
  const seen: string[] = [];
  server.use(
    http.get(TOOLKIT_ROUTE, ({ params }) => {
      const id = String(params['toolkitId']);
      seen.push(id);
      const row = rows[id];
      return row === undefined
        ? HttpResponse.json({ error: 'toolkit not found' }, { status: 404 })
        : HttpResponse.json(row);
    }),
  );
  return seen;
}

/** Serve the project's toolkit listing, and report how often it was read. */
function serveList(rows: readonly Record<string, unknown>[]): { readonly count: () => number } {
  let count = 0;
  server.use(
    http.get(LIST_ROUTE, () => {
      count += 1;
      return HttpResponse.json({ rows, total: rows.length });
    }),
  );
  return { count: () => count };
}

function wrapper(): (props: { children: ReactNode }) => React.JSX.Element {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('fetchInventoryToolkit', () => {
  it('reads the settings the invocations are configured from', async () => {
    serveToolkits({
      '00000042-0000-4000-8001-000000000000': {
        id: '00000042-0000-4000-8001-000000000000',
        name: 'Service inventory',
        type: 'inventory',
        settings: { bucket: 'graphs', llm_model: 'gpt-5', sources: [9010] },
      },
    });

    const context = await fetchInventoryToolkit('7', '00000042-0000-4000-8001-000000000000');
    expect(context.name).toBe('Service inventory');
    expect(context.settings).toMatchObject({ bucket: 'graphs', llm_model: 'gpt-5' });
    expect(context.toolkit['id']).toBe('00000042-0000-4000-8001-000000000000');
  });

  it('reads toolkit_config when there is no settings object', async () => {
    // The settings are what drive every invocation: an empty object here sends
    // an invoke with no bucket and no model, which reads the default bucket and
    // refuses to ingest.
    serveToolkits({ '00000042-0000-4000-8001-000000000000': { id: '00000042-0000-4000-8001-000000000000', toolkit_config: { bucket: 'cfg-graphs' } } });
    const context = await fetchInventoryToolkit('7', '00000042-0000-4000-8001-000000000000');
    expect(context.settings).toEqual({ bucket: 'cfg-graphs' });
  });

  it('answers empty settings rather than an array or a scalar', async () => {
    serveToolkits({ '00000042-0000-4000-8001-000000000000': { id: '00000042-0000-4000-8001-000000000000', settings: [], toolkit_config: 'graphs' } });
    await expect(fetchInventoryToolkit('7', '00000042-0000-4000-8001-000000000000')).resolves.toMatchObject({ settings: {} });
  });

  it('names an unnamed toolkit by its id, which is its address', async () => {
    // Hiding a row behind a missing label would make a graph unreachable.
    serveToolkits({ '00000042-0000-4000-8001-000000000000': { id: '00000042-0000-4000-8001-000000000000', settings: {} } });
    await expect(fetchInventoryToolkit('7', '00000042-0000-4000-8001-000000000000')).resolves.toMatchObject({ name: '00000042-0000-4000-8001-000000000000' });
  });

  it('survives a body that is not a row at all', async () => {
    server.use(http.get(TOOLKIT_ROUTE, () => HttpResponse.json(null)));
    await expect(fetchInventoryToolkit('7', '00000042-0000-4000-8001-000000000000')).resolves.toMatchObject({ name: '00000042-0000-4000-8001-000000000000', settings: {} });
  });
});

describe('listInventoryToolkits', () => {
  it('keeps the OWNING type only, and reads it off the envelope', async () => {
    // `inventory_search` references a graph another toolkit built; offering it
    // as a workspace gives the user a screen that can read nothing.
    serveList([
      { id: '00000001-0000-4000-8001-000000000000', type: 'github', name: 'Code' },
      { id: '00000042-0000-4000-8001-000000000000', type: 'inventory', name: 'Service inventory' },
      { id: '00000043-0000-4000-8001-000000000000', type: 'Inventory', name: 'Docs inventory' },
      { id: '00000044-0000-4000-8001-000000000000', type: 'inventory_search', name: 'Read-only' },
    ]);

    await expect(listInventoryToolkits('7')).resolves.toEqual([
      { id: '00000042-0000-4000-8001-000000000000', name: 'Service inventory' },
      { id: '00000043-0000-4000-8001-000000000000', name: 'Docs inventory' },
    ]);
  });

  it('falls back to the id when a row has no name', async () => {
    serveList([{ id: '00000042-0000-4000-8001-000000000000', type: 'inventory' }]);
    await expect(listInventoryToolkits('7')).resolves.toEqual([{ id: '00000042-0000-4000-8001-000000000000', name: '00000042-0000-4000-8001-000000000000' }]);
  });

  it('drops a row with no id, which has no address to open', async () => {
    serveList([{ type: 'inventory', name: 'nowhere' }]);
    await expect(listInventoryToolkits('7')).resolves.toEqual([]);
  });

  it('reads an empty listing as no inventories rather than throwing', async () => {
    serveList([]);
    await expect(listInventoryToolkits('7')).resolves.toEqual([]);
  });

  it('does not match a row whose type is an object', async () => {
    // `String(someObject)` is "[object Object]"; a row named after the failure
    // would be offered as a toolkit.
    serveList([{ id: '00000042-0000-4000-8001-000000000000', type: { name: 'inventory' } }]);
    await expect(listInventoryToolkits('7')).resolves.toEqual([]);
  });
});

describe('fetchSourceToolkitNames', () => {
  it('resolves every source label in ONE request', async () => {
    // A bare id is not something a user recognises, and a project with eight
    // sources would otherwise make eight requests to render eight labels.
    const list = serveList([
      { id: '00009010-0000-4000-8001-000000000000', name: 'Checkout repo', type: 'github' },
      { id: '00009011-0000-4000-8001-000000000000', type: 'confluence' },
      { name: 'no id here', type: 'github' },
    ]);

    const names = await fetchSourceToolkitNames('7');
    expect(list.count()).toBe(1);
    expect(names.get('00009010-0000-4000-8001-000000000000')).toEqual({ name: 'Checkout repo', type: 'github', repository: '', branch: 'main' });
    expect(names.get('00009011-0000-4000-8001-000000000000')).toEqual({ name: '00009011-0000-4000-8001-000000000000', type: 'confluence', repository: '', branch: 'main' });
    expect(names.size).toBe(2);
  });

  it('reads the repository and default branch each toolkit reads, as the engine does (issue 3924)', async () => {
    serveList([
      { id: '00000001-0000-4000-8001-000000000000', name: 'gh', type: 'github', settings: { repository: 'Org/Shop', active_branch: 'dev', base_branch: 'main' } },
      { id: '00000002-0000-4000-8001-000000000000', name: 'ado', type: 'ado_repos', settings: { project: 'P', repository_id: 'R', base_branch: 'develop' } },
      { id: '00000003-0000-4000-8001-000000000000', name: 'cfg', type: 'github', toolkit_config: { repository: 'org/shop' } },
      { id: '00000004-0000-4000-8001-000000000000', name: 'lab', type: 'gitlab', settings: { repository: 'org/shop' } },
      {
        id: '00000005-0000-4000-8001-000000000000',
        name: 'ghe',
        type: 'github',
        settings: { repository: 'org/shop', github_configuration: { base_url: 'https://GHE.example.com/api/v3/' } },
      },
    ]);

    const names = await fetchSourceToolkitNames('7');
    expect(names.get('00000001-0000-4000-8001-000000000000')).toMatchObject({ repository: 'github||org/shop', branch: 'dev' });
    expect(names.get('00000002-0000-4000-8001-000000000000')).toMatchObject({ repository: 'ado_repos||p/r', branch: 'develop' });
    expect(names.get('00000003-0000-4000-8001-000000000000')).toMatchObject({ repository: 'github||org/shop', branch: 'main' });
    // The same path on another provider, or on another host, is another repository.
    expect(names.get('00000004-0000-4000-8001-000000000000')).toMatchObject({ repository: 'gitlab||org/shop' });
    expect(names.get('00000005-0000-4000-8001-000000000000')).toMatchObject({ repository: 'github|ghe.example.com/api/v3|org/shop' });
  });
});

describe('the toolkit hooks', () => {
  it('reads one toolkit through useInventoryToolkit', async () => {
    serveToolkits({ '00000042-0000-4000-8001-000000000000': { id: '00000042-0000-4000-8001-000000000000', name: 'Service inventory', settings: { bucket: 'graphs' } } });
    const { result } = renderHook(() => useInventoryToolkit('7', '00000042-0000-4000-8001-000000000000'), { wrapper: wrapper() });
    await waitFor(() => {
      expect(result.current.data?.name).toBe('Service inventory');
    });
  });

  it('stays IDLE while either half of the address is missing', async () => {
    // Enabled with an empty id, the read fires at `/tool/prompt_lib//` and
    // 404s, which the screen shows as a broken toolkit.
    const seen = serveToolkits({});
    const { result } = renderHook(() => useInventoryToolkit('7', ''), { wrapper: wrapper() });
    await waitFor(() => {
      expect(result.current.fetchStatus).toBe('idle');
    });
    expect(seen).toEqual([]);
  });

  it('lists the project inventories through useInventoryToolkits', async () => {
    serveList([{ id: '00000042-0000-4000-8001-000000000000', type: 'inventory', name: 'Service inventory' }]);
    const { result } = renderHook(() => useInventoryToolkits('7'), { wrapper: wrapper() });
    await waitFor(() => {
      expect(result.current.data).toEqual([{ id: '00000042-0000-4000-8001-000000000000', name: 'Service inventory' }]);
    });
  });

  it('keeps the listing hooks idle for an unresolved project', async () => {
    const list = serveList([]);
    const { result } = renderHook(
      () => ({ toolkits: useInventoryToolkits(''), names: useSourceToolkitNames('') }),
      { wrapper: wrapper() },
    );
    await waitFor(() => {
      expect(result.current.toolkits.fetchStatus).toBe('idle');
    });
    expect(result.current.names.fetchStatus).toBe('idle');
    expect(list.count()).toBe(0);
  });

  it('resolves the source names through useSourceToolkitNames', async () => {
    serveList([{ id: '00009010-0000-4000-8001-000000000000', name: 'Checkout repo', type: 'github' }]);
    const { result } = renderHook(() => useSourceToolkitNames('7'), { wrapper: wrapper() });
    await waitFor(() => {
      expect(result.current.data?.get('00009010-0000-4000-8001-000000000000')?.name).toBe('Checkout repo');
    });
  });
});
