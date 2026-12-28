/**
 * The workspace harness shared by the workspace tests and the page tests:
 * one table of engine answers behind the provider's invoke route, and a
 * `Host` that stands in for the route (it holds the search and applies each
 * patch the workspace writes, as the route does).
 *
 * `atWidth` makes `matchMedia` answer as a screen of that width would, so a
 * test picks the phone, tablet or desktop layout.
 */
import { useState } from 'react';
import { http, HttpResponse } from 'msw';

import type { InventorySettings } from '@/entities/inventory';
import { server } from '@/test/setup';

import type { InventorySearch, InventorySearchPatch } from '../lib/inventoryView';
import { InventoryWorkspace } from '../ui/InventoryWorkspace';
import { renderWithProviders } from './testUtils';

export const BASE = 'http://elitea.test/api/v2';
export const INVOKE_ROUTE = `${BASE}/inventory/tools/:projectId/:family/:tool/invoke`;
export const INVOCATION_ROUTE = `${BASE}/inventory/invocations/:projectId/:family/:tool/:invocationId`;
export const TOOLKITS_ROUTE = `${BASE}/elitea_core/tools/prompt_lib/:projectId`;

export const SETTINGS = {
  bucket: 'graphs',
  llm_model: 'gpt-4o-mini',
  sources: ['00009110-0000-4000-8001-000000000000'],
  source_configs: { '00009110-0000-4000-8001-000000000000': { branch: 'main' } },
};

export const ENTITY = {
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
export const DOCUMENTS: Readonly<Record<string, unknown>> = {
  get_sources_status: { sources: [{ source: 'github:00009110-0000-4000-8001-000000000000', status: 'completed', entity_count: 6 }] },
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
export function serveInventory(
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
        rows: [{ id: '00009110-0000-4000-8001-000000000000', name: 'e2e-github', type: 'github' }],
        total: 1,
      }),
    ),
  );
  return invoked;
}

export const TOOLKIT = { id: '00000042-0000-4000-8001-000000000000', name: 'E2E Inventory', type: 'inventory' };

/** The URL as the route would hold it; `latest` is read by the URL tests. */
export const url: { latest: InventorySearch } = { latest: {} };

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
      projectId={'00000007-0000-4000-8001-000000000000'}
      toolkitId={'00000042-0000-4000-8001-000000000000'}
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

export function renderWorkspace(
  toolkit: Readonly<Record<string, unknown>> = TOOLKIT,
  settings: InventorySettings = SETTINGS,
  initial: InventorySearch = { tab: 'sources' },
  askModel = '',
) {
  return renderWithProviders(<Host toolkit={toolkit} settings={settings} initial={initial} askModel={askModel} />);
}


/** The phone, tablet and desktop widths the layouts switch at (MUI md, lg). */
export const WIDTHS = { phone: 600, tablet: 1000, desktop: 1250, wide: 1600 } as const;

function px(query: string, bound: 'min' | 'max'): number | null {
  const match = new RegExp(`${bound}-width:\\s*([\\d.]+)px`).exec(query);
  return match?.[1] === undefined ? null : Number(match[1]);
}

/**
 * Make `matchMedia` answer as a screen `width` pixels wide; returns the undo.
 * Each media query is matched on its min-width and max-width bounds.
 */
export function atWidth(width: number): () => void {
  const original = Object.getOwnPropertyDescriptor(window, 'matchMedia');
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (query: string) => {
      const min = px(query, 'min');
      const max = px(query, 'max');
      return {
        matches: (min === null || width >= min) && (max === null || width <= max),
        media: query,
        onchange: null,
        addListener: () => undefined,
        removeListener: () => undefined,
        addEventListener: () => undefined,
        removeEventListener: () => undefined,
        dispatchEvent: () => false,
      };
    },
  });
  return () => {
    if (original === undefined) Reflect.deleteProperty(window, 'matchMedia');
    else Object.defineProperty(window, 'matchMedia', original);
  };
}
