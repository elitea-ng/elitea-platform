/**
 * The Inventory workspace — the composition root of this application.
 *
 * WHAT THIS TESTS THAT THE SLICE TESTS CANNOT. Every feature below has its own
 * tests and every one of them passes with the workspace wired wrongly: the
 * defect class this repository keeps finding is two correct halves and no
 * connection between them (a panel rendered with a prop nothing sets, a
 * selection the detail pane never receives, a citation that moves a selection
 * on a tab the user cannot see). All four assertions below are about the WIRING
 * and would pass a slice-level suite regardless:
 *
 *   1. the Sources tab reads and renders the seeded source;
 *   2. a tab that is not on screen does NOT invoke — a read here is work on
 *      someone else's engine, not a cached GET;
 *   3. choosing an entity in the list opens it in the detail pane;
 *   4. a citation clicked in the ask drawer closes the drawer, switches to the
 *      Graph tab and opens the entity — three things, of which any two can
 *      work while the third does nothing visible.
 *
 * THE VIEW IS IN THE URL (issues 3971, 3972). The router is the page's, so
 * these tests stand a `Host` in for it: it holds the search and applies each
 * patch the workspace writes, as the route does. The workspace opens on
 * Graph when `get_stats` counts entities, and on Sources when it counts none
 * — so the Sources tests name `tab=sources`, as a link to that tab does.
 *
 * Cytoscape draws on a canvas jsdom does not have; its module is stubbed to
 * fail to load, and the Graph tab shows its "could not be loaded" notice.
 * The canvas itself is tested in `features/inventory-graph`.
 */
import './__mocks__/noCanvas.mock';

import { useState } from 'react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import type { InventorySettings } from '@/entities/inventory';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithProviders } from '../__tests__/testUtils';
import type { InventorySearch, InventorySearchPatch } from '../lib/inventoryView';
import { InventoryWorkspace } from './InventoryWorkspace';



const BASE = 'http://elitea.test/api/v2';
const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;
const TOOLKITS_ROUTE = `${BASE}/elitea_core/tools/prompt_lib/:projectId`;

const SETTINGS = {
  bucket: 'graphs',
  llm_model: 'gpt-4o-mini',
  sources: ['9110'],
  source_configs: { '9110': { branch: 'main' } },
};

const ENTITY = {
  id: 'code:checkout-service',
  name: 'CheckoutService',
  type: 'class',
  layer: 'application',
  source_toolkit: 'code',
  file_path: 'src/checkout/service.py',
};

/** The SPI envelope: a JSON string holding a list of result objects. */
function envelope(data: string): string {
  return JSON.stringify([{ object_type: 'message', result_target: 'response', data }]);
}

/** What each tool answers, as a JSON document under `output_format: 'json'`. */
const DOCUMENTS: Readonly<Record<string, unknown>> = {
  get_sources_status: { sources: [{ source: 'github:9110', status: 'completed', entity_count: 6 }] },
  get_ingestion_status: { running: false, last_status: 'completed' },
  get_stats: {
    node_count: 6,
    edge_count: 5,
    entities_by_type: { class: 3, function: 1, document: 2 },
    entities_by_layer: { application: 2, domain: 1 },
    source_toolkits: ['code', 'docs'],
  },
  get_cache_stats: { cached_graphs: 1, cache_size_bytes: 4096 },
  search_graph: { query: '', results: [ENTITY], total: 1 },
  get_entity: ENTITY,
  get_entity_neighbors: {
    entity_id: ENTITY.id,
    related: [{ entity_id: 'code:place-order', relation_type: 'defines', direction: 'outgoing' }],
  },
  // The engine's own shape: `citations`, an entity by NAME and a source file.
  investigate: {
    answer: 'CheckoutService places orders.',
    citations: [
      { entity_name: 'CheckoutService' },
      { source_toolkit: 'code', file_path: 'src/checkout/service.py' },
    ],
    tool_calls: [],
    tokens_in: 10,
    tokens_out: 5,
    total_tokens: 15,
  },
  // The estimate `run_ingestion` answers with `estimate_only` (issue 3889).
  run_ingestion: {
    files: 12,
    files_selected: 12,
    bytes: 48_000,
    chunks: 60,
    model_calls: 132,
    threshold: { files: 2000, chunks: 20_000 },
    confirmation_required: false,
  },
};

/** Every tool the workspace can reach, answered from one table. */
function serveInventory(
  overrides: Readonly<Record<string, unknown>> = {},
  bodies: Array<Record<string, unknown>> = [],
): string[] {
  const invoked: string[] = [];
  server.use(
    http.post(INVOKE_ROUTE, async ({ params, request }) => {
      const tool = String(params['tool']);
      invoked.push(tool);
      const body = (await request.json()) as { parameters?: Record<string, unknown> };
      bodies.push({ tool, ...body.parameters });
      return HttpResponse.json({ invocation_id: tool, status: 'Started' });
    }),
    http.get(INVOCATION_ROUTE, ({ params }) => {
      const tool = String(params['tool']);
      const document = overrides[tool] ?? DOCUMENTS[tool] ?? {};
      return HttpResponse.json({
        invocation_id: tool,
        status: 'Completed',
        result: envelope(JSON.stringify(document)),
      });
    }),
    http.get(TOOLKITS_ROUTE, () =>
      HttpResponse.json({
        rows: [{ id: 9110, name: 'e2e-github', type: 'github' }],
        total: 1,
      }),
    ),
  );
  return invoked;
}

const TOOLKIT = { id: 42, name: 'E2E Inventory', type: 'inventory' };

/** The URL as the route would hold it; `latest` is read by the URL tests. */
const url: { latest: InventorySearch } = { latest: {} };

/** Stands in for the route: holds the search, applies each patch. */
function Host({
  toolkit,
  settings,
  initial,
  askModel,
}: {
  readonly toolkit: Readonly<Record<string, unknown>>;
  readonly settings: InventorySettings;
  readonly initial: InventorySearch;
  readonly askModel: string;
}) {
  const [search, setSearch] = useState<InventorySearch>(initial);
  url.latest = search;
  return (
    <InventoryWorkspace
      projectId="7"
      toolkitId="42"
      name="E2E Inventory"
      settings={settings}
      toolkit={toolkit}
      search={search}
      askModel={askModel}
      onSearchChange={(patch: InventorySearchPatch) => {
        setSearch((current) => {
          const next: Record<string, string> = { ...current };
          for (const [key, value] of Object.entries(patch)) {
            if (value === undefined) continue;
            if (value === '') Reflect.deleteProperty(next, key);
            else next[key] = value;
          }
          return next;
        });
      }}
    />
  );
}

function renderWorkspace(
  toolkit: Readonly<Record<string, unknown>> = TOOLKIT,
  settings: InventorySettings = SETTINGS,
  initial: InventorySearch = { tab: 'sources' },
  askModel = '',
) {
  return renderWithProviders(<Host toolkit={toolkit} settings={settings} initial={initial} askModel={askModel} />);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
});
afterEach(() => {
  resetGeneratedClient();
});

describe('InventoryWorkspace', () => {
  it('opens on Sources and renders the configured source with its reported status', async () => {
    serveInventory();
    renderWorkspace();

    const row = await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });
    // The NAME comes from the project's toolkit listing and the STATUS from
    // `get_sources_status`. Both are joined reads; a mounted-but-unfetched
    // screen produces neither.
    expect(row).toHaveTextContent('e2e-github');
    expect(within(row).getByTestId('inventory-source-status')).toHaveAttribute('data-status', 'done');
  });

  it('names the inventory above the tabs and summarises its status (issue 3922)', async () => {
    serveInventory({
      get_sources_status: {
        sources: [
          {
            source: 'github:9110',
            status: 'completed',
            entity_count: 6,
            relation_count: 5,
            last_updated: '2026-12-16T09:30:00.000000',
          },
        ],
      },
    });
    renderWorkspace({ id: 42, name: 'E2E Inventory', type: 'inventory', description: 'Checkout services' });

    expect(screen.getByTestId('inventory-header-name')).toHaveTextContent('E2E Inventory');
    expect(screen.getByTestId('inventory-header-description')).toHaveTextContent('Checkout services');
    const summary = await screen.findByTestId('inventory-header-summary', undefined, { timeout: 10_000 });
    expect(summary).toHaveTextContent('Sources: 1 · Entities: 6 · Relations: 5 · Last completed run:');
    expect(screen.queryByTestId('inventory-header-empty')).toBeNull();
  });

  it('keeps the header on another tab, from the same status read', async () => {
    const invoked = serveInventory();
    renderWorkspace();
    await screen.findByTestId('inventory-header-summary', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-tab-stats'));
    await screen.findByTestId('inventory-stat-entities', undefined, { timeout: 10_000 });
    expect(screen.getByTestId('inventory-header-summary')).toHaveTextContent('Entities: 6');
    // One status read serves the header and the Sources tab.
    expect(invoked.filter((tool) => tool === 'get_sources_status')).toHaveLength(1);
  });

  it('tells a reader of an inventory with no source to add one first', async () => {
    serveInventory({ get_sources_status: { sources: [] } });
    renderWorkspace(TOOLKIT, { ...SETTINGS, sources: [], source_configs: {} });

    const hint = await screen.findByTestId('inventory-header-empty', undefined, { timeout: 10_000 });
    expect(hint).toHaveTextContent('Add a source, then run ingestion');
    expect(screen.getByTestId('inventory-header-summary')).toHaveTextContent('Sources: 0');
    expect(screen.getByTestId('inventory-header-summary')).toHaveTextContent('No completed run yet');
  });

  it('asks for a run, not a source, when the inventory has a source but no entities', async () => {
    serveInventory({
      get_sources_status: {
        sources: [{ source: 'github:9110', status: 'error', entity_count: 0, error_message: 'Interrupted: …' }],
      },
    });
    renderWorkspace();

    const hint = await screen.findByTestId('inventory-header-empty', undefined, { timeout: 10_000 });
    expect(hint).toHaveTextContent('Run ingestion to build');
    expect(hint).not.toHaveTextContent('Add a source');
  });

  it('shows no hint while the first run is under way', async () => {
    serveInventory({
      get_sources_status: { sources: [{ source: 'github:9110', status: 'in_progress', entity_count: 0 }] },
    });
    renderWorkspace();

    await screen.findByTestId('inventory-header-summary', undefined, { timeout: 10_000 });
    expect(screen.queryByTestId('inventory-header-empty')).toBeNull();
  });

  it('counts the entities removed sources left in the graph, but not the sources', async () => {
    // The e2e fixture's shape: one configured source not ingested yet, and two
    // removed sources whose entities are still in the graph.
    serveInventory({
      get_sources_status: {
        sources: [
          { source: 'code', status: 'completed', entity_count: 4, relation_count: 3 },
          { source: 'docs', status: 'completed', entity_count: 2, relation_count: 2 },
        ],
      },
    });
    renderWorkspace();

    const summary = await screen.findByTestId('inventory-header-summary', undefined, { timeout: 10_000 });
    expect(summary).toHaveTextContent('Sources: 1 · Entities: 6 · Relations: 5');
    expect(screen.queryByTestId('inventory-header-empty')).toBeNull();
  });

  it('leaves out what the status rows do not report, as the e2e fixture does', async () => {
    // Removed sources reported Done with entity counts only: no relation
    // count and no time. Unknown is not 0, and Done is not "never run".
    serveInventory({
      get_sources_status: {
        sources: [
          { source: 'code', status: 'completed', entity_count: 4 },
          { source: 'docs', status: 'completed', entity_count: 2 },
        ],
      },
    });
    renderWorkspace();

    const summary = await screen.findByTestId('inventory-header-summary', undefined, { timeout: 10_000 });
    expect(summary).toHaveTextContent(/^Sources: 1 · Entities: 6$/);
    expect(screen.queryByTestId('inventory-header-empty')).toBeNull();
  });

  it('says so when the status cannot be read', async () => {
    serveInventory();
    server.use(http.post(INVOKE_ROUTE, () => HttpResponse.json({ detail: 'down' }, { status: 503 })));
    renderWorkspace();

    expect(
      await screen.findByTestId('inventory-header-status-failed', undefined, { timeout: 10_000 }),
    ).toHaveTextContent('could not be read');
    expect(screen.queryByTestId('inventory-header-summary')).toBeNull();
  });

  it('does NOT read the graph while the Graph tab is closed', async () => {
    const invoked = serveInventory();
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    // A read here is an invocation on the provider's engine. A workspace that
    // ran every panel's read on mount would do four runs of the graph to show
    // one tab.
    expect(invoked).toContain('get_sources_status');
    expect(invoked).not.toContain('search_graph');
    expect(invoked).not.toContain('get_cache_stats');
  });

  it('on a phone, walks the graph only once the canvas is shown (issue 3972 review)', async () => {
    const original = Object.getOwnPropertyDescriptor(window, 'matchMedia');
    // Every max-width query matches: a phone-sized screen.
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: (query: string) => ({
        matches: query.includes('max-width'),
        media: query,
        onchange: null,
        addListener: () => undefined,
        removeListener: () => undefined,
        addEventListener: () => undefined,
        removeEventListener: () => undefined,
        dispatchEvent: () => false,
      }),
    });
    try {
      const user = userEvent.setup();
      const invoked = serveInventory();
      renderWorkspace(TOOLKIT, SETTINGS, { tab: 'graph' });
      await screen.findByTestId('inventory-entity-list', undefined, { timeout: 10_000 });
      expect(invoked).not.toContain('get_subgraph');
      await user.click(screen.getByTestId('inventory-graph-show-canvas'));
      await waitFor(
        () => {
          expect(invoked).toContain('get_subgraph');
        },
        { timeout: 10_000 },
      );
    } finally {
      if (original === undefined) Reflect.deleteProperty(window, 'matchMedia');
      else Object.defineProperty(window, 'matchMedia', original);
    }
  });

  it('opens the entity a reader chooses in the list', async () => {
    serveInventory();
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-tab-entities'));
    const entity = await screen.findByTestId('inventory-entity-row', undefined, { timeout: 10_000 });
    await userEvent.click(entity);

    const detail = await screen.findByTestId('inventory-entity-detail', undefined, { timeout: 10_000 });
    expect(detail).toHaveTextContent('CheckoutService');
    // The NEIGHBOUR read is the second half of the detail: an entity with no
    // edges rendered is a table row with extra steps.
    expect(await screen.findByTestId('inventory-entity-relations')).toHaveTextContent('code:place-order');
  });

  it('follows a citation from the ask drawer onto the Graph tab', async () => {
    const bodies: Array<Record<string, unknown>> = [];
    serveInventory({}, bodies);
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-open-ask'));
    const input = await screen.findByTestId('inventory-ask-input');
    await userEvent.type(input, 'What places orders?');
    await userEvent.click(screen.getByTestId('inventory-ask-send'));

    const citations = await screen.findAllByTestId('inventory-ask-citation', undefined, { timeout: 15_000 });
    expect(citations).toHaveLength(2);
    const entityChip = citations.find((chip) => chip.dataset['citationKind'] === 'entity');
    await userEvent.click(entityChip as HTMLElement);

    // Three things at once, and any two can work while the third is silent:
    // the drawer closes, the Graph tab is selected, and the entity opens.
    await waitFor(() => {
      expect(screen.queryByTestId('inventory-ask-input')).toBeNull();
    });
    expect(screen.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'graph');
    // The graph is seeded on the cited entity, and it is the selection.
    expect(url.latest).toMatchObject({ tab: 'graph', seed: ENTITY.id, entity: ENTITY.id });
    // Below the wide layout the inspector is a drawer: its Details tab shows the entity.
    await userEvent.click(screen.getByTestId('inventory-graph-open-inspector'));
    const detail = await screen.findByTestId('inventory-entity-detail', undefined, { timeout: 10_000 });
    expect(detail).toHaveTextContent('CheckoutService');
    // The cited NAME is resolved first, then the entity opens by its ID — the
    // neighbours read takes an exact id, so opening by name left the
    // relations empty (#3969 review).
    const entityReads = bodies.filter((body) => body['tool'] === 'get_entity').map((body) => body['entity_name']);
    expect(entityReads[0]).toBe('CheckoutService');
    await waitFor(() => {
      expect(bodies.find((body) => body['tool'] === 'get_entity_neighbors')?.['entity_id']).toBe(ENTITY.id);
    });
  });

  it('shows the statistics and the maintenance controls on the Statistics tab', async () => {
    serveInventory();
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-tab-stats'));
    expect(await screen.findByTestId('inventory-stat-entities', undefined, { timeout: 10_000 })).toHaveTextContent('6');
    expect(screen.getByTestId('inventory-stats-by-type')).toHaveTextContent('class: 3');
    expect(screen.getByTestId('inventory-normalize-types')).toBeEnabled();
  });

  it('offers the project’s repository toolkits as sources to add', async () => {
    serveInventory();
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-add-source'));
    // 9110 is already a source, and it is the project's only repository
    // toolkit — so the dialog must say "already a source", not "create one".
    const empty = await screen.findByTestId('inventory-no-candidates');
    expect(empty).toHaveTextContent(/already a source/i);
  });
  it('offers only the repository toolkits that are not sources yet', async () => {
    serveInventory();
    server.use(
      http.get(TOOLKITS_ROUTE, () =>
        HttpResponse.json({
          rows: [
            { id: 9110, name: 'e2e-github', type: 'github' },
            { id: 9111, name: 'docs-repo', type: 'GitHub' },
            { id: 9200, name: 'team-chat', type: 'slack' },
          ],
          total: 3,
        }),
      ),
    );
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-add-source'));
    // 9110 is already a source and 9200 is not a repository: only 9111 is offered.
    const candidates = await screen.findAllByTestId('inventory-source-candidate');
    expect(candidates.map((row) => row.getAttribute('data-toolkit-id'))).toEqual(['9111']);
  });

  it('shows the estimate first, then starts the ingestion the reader confirmed', async () => {
    const bodies: Array<Record<string, unknown>> = [];
    serveInventory({}, bodies);
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-run-ingestion'));

    // The click asks for the ESTIMATE, not the run (issue 3889): the numbers
    // are on screen before anything is read for the model.
    const dialog = await screen.findByTestId('inventory-estimate-dialog');
    expect(
      await within(dialog).findByTestId('inventory-estimate-chunks', undefined, { timeout: 10_000 }),
    ).toHaveTextContent('60');
    expect(bodies.filter((body) => body['tool'] === 'run_ingestion')).toEqual([
      { tool: 'run_ingestion', toolkit_id: 9110, estimate_only: true, output_format: 'json' },
    ]);

    await userEvent.click(screen.getByTestId('inventory-estimate-run'));

    // The BANNER is the evidence: an ingestion is minutes long, and a spinner
    // for minutes is indistinguishable from a request that was never sent.
    const banner = await screen.findByTestId('inventory-ingestion-banner', undefined, { timeout: 10_000 });
    expect(banner).toBeVisible();
    // The run carries the confirmation: the user saw the numbers.
    expect(bodies.filter((body) => body['tool'] === 'run_ingestion').at(-1)).toEqual({
      tool: 'run_ingestion',
      toolkit_id: 9110,
      confirm: true,
    });
  });

  it('runs a run above the threshold only after the reader accepts its numbers', async () => {
    const bodies: Array<Record<string, unknown>> = [];
    serveInventory(
      {
        run_ingestion: {
          ...(DOCUMENTS['run_ingestion'] as Record<string, unknown>),
          files: 26_037,
          chunks: 302_000,
          model_calls: 626_000,
          confirmation_required: true,
        },
      },
      bodies,
    );
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-run-ingestion'));
    const accept = await screen.findByTestId('inventory-estimate-accept', undefined, { timeout: 10_000 });
    // The confirmation NAMES the numbers it confirms.
    expect(accept).toHaveTextContent((26_037).toLocaleString());
    expect(accept).toHaveTextContent((626_000).toLocaleString());
    const run = screen.getByTestId('inventory-estimate-run');
    expect(run).toBeDisabled();

    await userEvent.click(within(accept).getByRole('checkbox'));
    expect(run).toBeEnabled();
    await userEvent.click(run);
    await waitFor(() => {
      expect(bodies.filter((body) => body['tool'] === 'run_ingestion')).toHaveLength(2);
    });
  });

  it('saves a source scope into source_configs, one pattern per line', async () => {
    serveInventory();
    const saved: unknown[] = [];
    server.use(
      http.put(`${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`, async ({ request }) => {
        const body = (await request.json()) as { settings?: { source_configs?: unknown } };
        saved.push(body.settings?.source_configs);
        return HttpResponse.json({ ok: true });
      }),
    );
    renderWorkspace();
    const row = await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });
    expect(within(row).getByTestId('inventory-source-scope')).toHaveTextContent('every supported file');

    await userEvent.click(screen.getByTestId('inventory-edit-scope'));
    await userEvent.type(await screen.findByTestId('inventory-scope-include'), 'services/a/*.go{Enter}docs/*');
    await userEvent.type(screen.getByTestId('inventory-scope-exclude'), '*_test.go');
    await userEvent.click(screen.getByTestId('inventory-scope-save'));

    await waitFor(() => {
      expect(saved).toEqual([
        {
          '9110': { branch: 'main', file_patterns: 'services/a/*.go,docs/*', exclude_patterns: '*_test.go' },
        },
      ]);
    });
  });

  it('saves a source list without the source the reader removed', async () => {
    serveInventory();
    const saved: unknown[] = [];
    server.use(
      http.put(`${BASE}/elitea_core/tool/prompt_lib/:projectId/:toolkitId`, async ({ request }) => {
        const body = (await request.json()) as { settings?: { sources?: unknown } };
        saved.push(body.settings?.sources);
        return HttpResponse.json({ ok: true });
      }),
    );
    renderWorkspace();
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-remove-source'));

    // The only configured source is gone, and the PUT carries the new list —
    // not a patch, and not the old list with a flag on it.
    await waitFor(() => {
      expect(saved).toEqual([[]]);
    });
  });

  it('narrows the entity list through the provider when a query is submitted', async () => {
    const invoked = serveInventory();
    renderWorkspace(TOOLKIT, SETTINGS, { tab: 'entities' });
    await screen.findByTestId('inventory-entity-row', undefined, { timeout: 10_000 });

    invoked.length = 0;
    await userEvent.type(screen.getByTestId('inventory-search-input'), 'checkout');
    // NOT on every keystroke: each one would be an invocation on the engine.
    expect(invoked).toEqual([]);

    await userEvent.click(screen.getByTestId('inventory-search-submit'));
    await waitFor(() => {
      expect(invoked).toContain('search_graph');
    });
    expect(url.latest).toMatchObject({ tab: 'entities', q: 'checkout' });
  });

  describe('the opening tab (issue 3972)', () => {
    it('opens on Graph when the graph holds entities', async () => {
      serveInventory();
      renderWorkspace(TOOLKIT, SETTINGS, {});
      await waitFor(() => {
        expect(screen.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'graph');
      });
      expect(screen.getByTestId('inventory-tab-graph')).toHaveAttribute('aria-selected', 'true');
      // No canvas in jsdom: the tab says so rather than showing an empty box.
      expect(await screen.findByTestId('inventory-graph-canvas-failed', undefined, { timeout: 10_000 })).toBeVisible();
    });

    it('opens on Sources when the graph is empty', async () => {
      serveInventory({ get_stats: { node_count: 0, edge_count: 0, entities_by_type: {}, entities_by_layer: {} } });
      renderWorkspace(TOOLKIT, SETTINGS, {});
      expect(await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 })).toBeVisible();
      expect(screen.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'sources');
    });

    it('opens on the tab the URL names, over the graph size', async () => {
      serveInventory();
      renderWorkspace(TOOLKIT, SETTINGS, { tab: 'stats' });
      expect(await screen.findByTestId('inventory-stat-entities', undefined, { timeout: 10_000 })).toHaveTextContent('6');
    });
  });

  describe('the paged list in the URL (issue 3971)', () => {
    it('reads the page the URL names, and writes the next one', async () => {
      const bodies: Array<Record<string, unknown>> = [];
      serveInventory({ search_graph: { query: '', results: [ENTITY], total: 120, offset: 50, limit: 50 } }, bodies);
      renderWorkspace(TOOLKIT, SETTINGS, { tab: 'entities', page: '2', size: '50' });

      const pager = await screen.findByTestId('inventory-entity-pagination', undefined, { timeout: 10_000 });
      expect(pager).toHaveTextContent('51–100 of 120');
      expect(bodies.find((body) => body['tool'] === 'search_graph')).toMatchObject({ top_k: 50, offset: 50 });

      await userEvent.click(within(pager).getByRole('button', { name: 'Next page' }));
      expect(url.latest).toMatchObject({ page: '3', size: '50' });
    });

    it('returns to page 1 when a facet changes', async () => {
      serveInventory();
      renderWorkspace(TOOLKIT, SETTINGS, { tab: 'entities', page: '4' });
      await screen.findByTestId('inventory-entity-row', undefined, { timeout: 10_000 });
      const combobox = screen.getByTestId('inventory-filter-type').parentElement?.querySelector('[role="combobox"]');
      await userEvent.click(combobox as HTMLElement);
      await userEvent.click(within(await screen.findByRole('listbox')).getByRole('option', { name: 'class' }));
      expect(url.latest).toMatchObject({ tab: 'entities', type: 'class' });
      expect(url.latest).not.toHaveProperty('page');
    });
  });

  it('asks with the model the page chose (issue 3971)', async () => {
    const bodies: Array<Record<string, unknown>> = [];
    serveInventory({}, bodies);
    renderWorkspace(TOOLKIT, SETTINGS, { tab: 'sources' }, 'gpt-4.1-mini');
    await screen.findByTestId('inventory-source-row', undefined, { timeout: 10_000 });

    await userEvent.click(screen.getByTestId('inventory-open-ask'));
    await userEvent.type(await screen.findByTestId('inventory-ask-input'), 'What places orders?');
    await userEvent.click(screen.getByTestId('inventory-ask-send'));
    await screen.findAllByTestId('inventory-ask-citation', undefined, { timeout: 15_000 });
    expect(bodies.find((body) => body['tool'] === 'investigate')).toMatchObject({ llm_model: 'gpt-4.1-mini' });
  });
});
