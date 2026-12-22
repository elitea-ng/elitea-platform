import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { indexBuildBlockedReason } from '../../lib/helpers/indexGates';
import { useIndexesStore } from '../../model/indexesStore';

import { IndexActions } from './IndexActions';
import type { IndexActionsProps } from './IndexActions';

/**
 * Issues 3474 (Index data turned off blocks every build control) and 3505
 * (the Schedule control works from the index's Run view; its tooltip names
 * a block that exists). Same harness as `IndexActions.test.tsx`, split out to
 * keep that file under the 400-line budget.
 */
const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const INDEX_DATA_OFF = indexBuildBlockedReason({ settings: { selected_tools: ['search_index', 'get_issues'] } });

const baseProps: Omit<IndexActionsProps, 'useToolkitSchemas'> = {
  activeView: 'run',
  index: { id: '1', metadata: { collection: 'my-index', state: 'completed' } },
  view: 'edit',
  toolkitId: 'tk-1',
  onDiscard: vi.fn(),
  indexData: vi.fn(),
  handleDeleteIndex: vi.fn(),
  selectedIndexTools: ['index_data', 'search_index', 'remove_index'],
  onCancelIndexing: vi.fn(),
  userPermissions: ['models.applications.index_meta.edit'],
  buildBlockedReason: null,
};

function renderActions(overrides: Partial<IndexActionsProps> = {}) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const rootRoute = createRootRoute({
    component: () => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider
          theme={theme}
          defaultMode={DEFAULT_COLOR_SCHEME}
        >
          <IndexActions
            {...baseProps}
            useToolkitSchemas={() => ({ toolkitSchemas: {}, isFetching: false })}
            {...overrides}
          />
        </ThemeProvider>
      </QueryClientProvider>
    ),
  });
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
    context: { auth: { getSelectedProjectId: () => 'proj-1' } },
  });
  return render(<RouterProvider router={router} />);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  useIndexesStore.setState({ tempIndexes: [], indexPatches: {}, toolkitScheduler: {}, selectedHistoryItem: null });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('IndexActions — Index data turned off (issue 3474)', () => {
  it('the helper gives the v1 tooltip', () => {
    expect(INDEX_DATA_OFF).toBe('Enable the “Index data” tool to activate indexing');
  });

  it('disables Index on a new index', async () => {
    renderActions({ view: 'create', isValidForm: true, buildBlockedReason: INDEX_DATA_OFF });
    expect(await screen.findByRole('button', { name: 'Index' })).toBeDisabled();
  });

  it('disables Reindex on the Configuration view', async () => {
    renderActions({ activeView: 'configuration', buildBlockedReason: INDEX_DATA_OFF });
    expect(await screen.findByRole('button', { name: 'Reindex' })).toBeDisabled();
  });

  it('disables Save & Reindex but keeps Save', async () => {
    const configSave = { isDirty: true, isSaving: false, onSave: vi.fn(), onSaveAndReindex: vi.fn(), checkCanSave: () => true };
    renderActions({ activeView: 'configuration', configSave, buildBlockedReason: INDEX_DATA_OFF });
    expect(await screen.findByRole('button', { name: 'Save' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Save & Reindex' })).toBeDisabled();
  });

  it('disables turning the schedule on', async () => {
    renderActions({ activeView: 'configuration', buildBlockedReason: INDEX_DATA_OFF });
    expect(await screen.findByRole('switch')).toBeDisabled();
  });

  it('keeps every control enabled when the toolkit selects no tools (unrestricted)', async () => {
    renderActions({ activeView: 'configuration', buildBlockedReason: indexBuildBlockedReason({ settings: { selected_tools: [] } }) });
    expect(await screen.findByRole('button', { name: 'Reindex' })).toBeEnabled();
    expect(screen.getByRole('switch')).toBeEnabled();
  });
});

describe('IndexActions — Schedule from the Run view (issue 3505)', () => {
  it('the Schedule switch and settings work on the Run view, for a toolkit without credentials', async () => {
    renderActions({ activeView: 'run' });
    expect(await screen.findByRole('switch')).toBeEnabled();
    expect(screen.getByTestId('index-schedule-settings')).toHaveStyle({ cursor: 'pointer' });
  });

  it('only a selected History entry blocks the schedule, and it never points at a "Configuration" tab', async () => {
    useIndexesStore.setState({ selectedHistoryItem: { id: 'h1' } });
    renderActions({ activeView: 'history' });
    const switchInput = await screen.findByRole('switch');
    expect(switchInput).toBeDisabled();
    // The switch and its gear are blocked for the same reason, so both tooltips carry it: exactly those two.
    const labelled = screen.getAllByLabelText('Close the History entry to change the schedule');
    expect(labelled).toHaveLength(2);
    expect(labelled).toContain(screen.getByTestId('index-schedule-settings'));
    expect(labelled.some((element) => element.contains(switchInput))).toBe(true);
    expect(screen.queryByLabelText('Go to "Configuration" tab to configure scheduling')).not.toBeInTheDocument();
  });

  it('Reindex off the Configuration view names the switch to use', async () => {
    renderActions({ activeView: 'run' });
    expect(await screen.findByRole('button', { name: 'Reindex' })).toBeDisabled();
    expect(screen.getByLabelText('Switch this index to Configuration (above) to reindex')).toBeInTheDocument();
  });
});

describe('IndexActions — a schedule that was not saved (issue 3940)', () => {
  it('reports the reason the server gave', async () => {
    const reason = 'Scheduled indexing is switched off on this deployment, so the schedule cannot be turned on.';
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: false, error: reason, code: 'index.scheduling_disabled' }), {
        status: 409,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    vi.stubGlobal('fetch', fetchMock);
    try {
      const onError = vi.fn();
      renderActions({ onError });
      await userEvent.click(await screen.findByRole('switch'));
      await waitFor(() => expect(onError).toHaveBeenCalledWith(reason));
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
