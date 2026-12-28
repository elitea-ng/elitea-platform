import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { fireEvent, render, screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { Toolkit } from '@/entities/toolkit';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { getListToolkitInstancesMockHandler } from '@/shared/api/generated/toolkits/toolkits.msw';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { InstanceAddSection } from './ToolMenuSections';

/**
 * #3982: the agent toolkit picker over the SERVED catalogue verdict. DeepWiki's
 * and Inventory's agent toolkits (`wikis_query`, `wiki_query`,
 * `inventory_search`) are listed, disabled with the server's reason, and a
 * click does not attach them; a type the catalogue offers still attaches. Both
 * reads are answered at the network boundary.
 */

const BASE = '/api/v2';
const REASON = "Agents, chats and pipelines can't use this toolkit yet: this deployment's agent worker does not run toolkits from the wikis provider.";
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

const ROWS = [
  { id: '00000001-0000-4000-8001-000000000000', name: 'Docs wiki', type: 'wikis_query' },
  { id: '00000002-0000-4000-8001-000000000000', name: 'All wikis', type: 'wiki_query' },
  { id: '00000003-0000-4000-8001-000000000000', name: 'Code graph', type: 'inventory_search' },
  { id: '00000004-0000-4000-8001-000000000000', name: 'Repo', type: 'github' },
];

function unavailable(reason: string): Readonly<Record<string, unknown>> {
  return { metadata: { hidden: true, unavailable: true, unavailable_reason: reason } };
}

const CATALOGUE: Readonly<Record<string, unknown>> = {
  wikis_query: unavailable(REASON),
  wiki_query: unavailable(REASON),
  inventory_search: unavailable(REASON),
  github: { metadata: { label: 'GitHub' } },
};

function serve(catalogue: Readonly<Record<string, unknown>> | null): void {
  server.use(
    getListToolkitInstancesMockHandler({ rows: ROWS, total: ROWS.length } as never),
    http.get(`${BASE}/elitea_core/toolkits/prompt_lib/:projectId`, () =>
      catalogue === null ? HttpResponse.json({ error: 'down' }, { status: 500 }) : HttpResponse.json(catalogue),
    ),
  );
}

function renderPicker(onAttach: (toolkit: Toolkit) => void): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Root() {
    return (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider
          theme={theme}
          defaultMode={DEFAULT_COLOR_SCHEME}
        >
          <InstanceAddSection
            copy={{ label: 'Toolkit', searchPlaceholder: 'Search toolkits', emptyMessage: 'No toolkits' }}
            isEntityUnsaved={false}
            tooltip=""
            isMcp={false}
            projectId={'00000001-0000-4000-8001-000000000000'}
            addedToolkitIds={new Set()}
            onAttach={onAttach}
            createRoute="/toolkits/create"
            sourceApplicationId={'00000007-0000-4000-8001-000000000000'}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
  }
  const router = createRouter({
    routeTree: createRootRoute({ component: Root }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  render(<RouterProvider router={router} />);
}

async function openPicker(): Promise<void> {
  fireEvent.click(await screen.findByRole('button', { name: 'Toolkit' }));
  await screen.findByText('Repo');
}

describe('agent toolkit picker — provider toolkits the worker cannot run (#3982)', () => {
  beforeEach(() => {
    configureGeneratedClient({ baseUrl: BASE });
  });

  afterEach(() => {
    resetGeneratedClient();
  });

  it('lists wikis_query, wiki_query and inventory_search disabled with the reason, and does not attach them', async () => {
    serve(CATALOGUE);
    const onAttach = vi.fn();
    renderPicker(onAttach);
    await openPicker();

    for (const id of ['00000001-0000-4000-8001-000000000000', '00000002-0000-4000-8001-000000000000', '00000003-0000-4000-8001-000000000000']) {
      const row = await screen.findByTestId(`tool-menu-row-disabled-${id}`);
      expect(row).toHaveAttribute('aria-disabled', 'true');
      fireEvent.click(row);
    }
    expect(screen.getAllByText(REASON)).toHaveLength(3);
    expect(onAttach).not.toHaveBeenCalled();

    fireEvent.click(screen.getByText('Repo'));
    expect(onAttach).toHaveBeenCalledWith(expect.objectContaining({ name: 'Repo', type: 'github' }));
  });

  it('attaches one once the catalogue stops marking it (the worker learned the type)', async () => {
    serve({ ...CATALOGUE, wikis_query: { metadata: { label: 'wikis_query' } } });
    const onAttach = vi.fn();
    renderPicker(onAttach);
    await openPicker();
    await screen.findByTestId('tool-menu-row-disabled-00000002-0000-4000-8001-000000000000');

    expect(screen.queryByTestId('tool-menu-row-disabled-00000001-0000-4000-8001-000000000000')).not.toBeInTheDocument();
    fireEvent.click(screen.getByText('Docs wiki'));
    expect(onAttach).toHaveBeenCalledWith(expect.objectContaining({ name: 'Docs wiki', type: 'wikis_query' }));
  });

  it('does not read a catalogue that failed to load as "unavailable"', async () => {
    serve(null);
    renderPicker(vi.fn());
    await openPicker();
    expect(screen.queryByTestId('tool-menu-row-disabled-00000001-0000-4000-8001-000000000000')).not.toBeInTheDocument();
  });
});
