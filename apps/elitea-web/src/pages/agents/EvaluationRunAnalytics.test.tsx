/** The Analytics page of a run at its own address (issue 4144): tabs, states, permission, reload and Back. */
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Outlet, RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { ANALYTICS, RUN } from '@/features/agent-evaluation/__tests__/runAnalyticsFixtures';
import { getGetApplicationMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, buildEliteaTheme } from '@/shared/brand';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { EvaluationRunAnalytics } from './EvaluationRunAnalytics';
import { useEvaluationRunsLink } from './lib/useEvaluationRunsLink';

const ADDRESS = '/agents/latest/00000042-0000-4000-8001-000000000000/evaluation-runs/9';

/** Stands in for the editor: the link it gives to the page, and where it opens. */
function Editor() {
  const link = useEvaluationRunsLink('latest', '00000042-0000-4000-8001-000000000000');
  return (
    <button type="button" onClick={() => link.onOpenAnalytics('9')}>
      {link.startOnRuns ? 'editor on runs' : 'editor'}
    </button>
  );
}

function open(address: string) {
  const root = createRootRoute({ component: Outlet });
  const text = (value: unknown) => (typeof value === 'string' ? value : undefined);
  const editor = createRoute({
    getParentRoute: () => root,
    path: '/agents/$tab/$agentId',
    validateSearch: (search: Record<string, unknown>) => ({ evaluation_view: text(search['evaluation_view']) }),
    component: Editor,
  });
  const page = createRoute({
    getParentRoute: () => root,
    path: '/agents/$tab/$agentId/evaluation-runs/$runId',
    validateSearch: (search: Record<string, unknown>) => ({ tab: text(search['tab']) }),
    component: EvaluationRunAnalytics,
  });
  const router = createRouter({
    routeTree: root.addChildren([editor, page]),
    history: createMemoryHistory({ initialEntries: [address] }),
    context: { auth: { getSelectedProjectId: () => '00000001-0000-4000-8001-000000000000' } },
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  return router;
}

function serve(analytics: () => Response, run: unknown = RUN): void {
  const list = (rows: readonly unknown[]) => () => HttpResponse.json({ rows, total: rows.length });
  server.use(
    getGetApplicationMockHandler({
      id: '00000042-0000-4000-8001-000000000000',
      name: 'My Agent',
      description: '',
      icon: '',
      owner_id: '1',
      created_at: '2026-01-01T00:00:00Z',
      versions: [{ id: '00000001-0000-4000-8001-000000000000', name: 'base', status: 'draft', agent_type: 'classic', created_at: '2026-01-01T00:00:00Z' }],
    }),
    http.get('*/auth/permissions/prompt_lib/:projectId', () =>
      HttpResponse.json(
        [PERMISSIONS.evaluation.runRead, PERMISSIONS.evaluation.datasetRead].map((name) => ({ name, enabled: true })),
      ),
    ),
    http.get('*/elitea_core/eval_run/prompt_lib/:projectId/:runId', () => HttpResponse.json(run as object)),
    http.get('*/elitea_core/eval_datasets/prompt_lib/:projectId', list([{ id: '5', name: 'Support answers' }])),
    http.get('*/elitea_core/eval_suites/prompt_lib/:projectId', list([{ id: '4', name: 'Nightly' }])),
    http.get('*/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId', analytics),
  );
}

const usage = (changes: object = {}) => () => HttpResponse.json({ ...ANALYTICS, ...changes });

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('the Analytics page of a run', () => {
  it('names the run and opens on Costs, with rows by user and by model', async () => {
    serve(usage());
    open(ADDRESS);

    const costs = await screen.findByTestId('run-analytics-costs');
    expect(screen.getAllByRole('tab').map((tab) => tab.textContent)).toEqual(['Costs', 'Tokens', 'Tools', 'Health']);
    expect(costs).toHaveTextContent(/Settled: \D*0\.06 billed/);
    await waitFor(() =>
      expect(screen.getByTestId('run-analytics-header')).toHaveTextContent(/^Run: .+ · Suite: Nightly · Dataset: Support answers · Version: base$/),
    );
    expect(screen.getByTestId('run-analytics-users')).toHaveTextContent('Ada');
    expect(screen.getByTestId('run-analytics-users')).toHaveTextContent('No user recorded');
    expect(screen.getByTestId('run-analytics-models')).toHaveTextContent('judge-model');
  });

  it('reads a cost with an unpriced call as Unknown and never as $0', async () => {
    const unknown = { state: 'evaluation.cost_unknown', reason: 'evaluation.cost_unpriced', expected_calls: 5, billed_calls: 4 };
    const unpriced = { unpriced_calls: 1, settlement: unknown, total_cost: 0, input_cost: 0, output_cost: 0 };
    serve(
      usage({
        settlement: unknown,
        totals: { ...ANALYTICS.totals, ...unpriced },
        by_user: (ANALYTICS.by_user ?? []).map((row) => ({ ...row, ...unpriced })),
        by_model: [],
      }),
    );
    open(ADDRESS);

    expect(await screen.findByTestId('run-analytics-costs')).toHaveTextContent('Unknown: a model call has no price');
    expect(screen.getByTestId('run-analytics-costs')).not.toHaveTextContent('$');
    expect(screen.getByTestId('run-analytics-users')).toHaveTextContent('Unknown');
    expect(screen.getByTestId('run-analytics-users')).not.toHaveTextContent('$');
  });

  it('names the provider, and does not show a row that only the ledger has as free', async () => {
    const [first] = ANALYTICS.by_model ?? [];
    serve(usage({ by_model: [{ ...first, model: 'lost', llm_calls: 0, total_tokens: 0, total_cost: undefined }], by_user: [] }));
    open(ADDRESS);
    const models = await screen.findByTestId('run-analytics-models');
    expect(models).toHaveTextContent('p / lost');
    expect(models).toHaveTextContent('0.04');
    expect(models).toHaveTextContent('not recorded');
    expect(models).not.toHaveTextContent('0.00');
  });

  it('does not show a run of another agent', async () => {
    serve(usage(), { ...RUN, application_id: '00000007-0000-4000-8001-000000000000' });
    open(ADDRESS);
    expect(await screen.findByTestId('run-analytics-no-run')).toBeInTheDocument();
    expect(screen.queryByTestId('run-analytics')).not.toBeInTheDocument();
  });

  it('opens the tab of the address after a reload', async () => {
    serve(usage());
    open(`${ADDRESS}?tab=tools`);

    const tools = await screen.findByTestId('run-analytics-tools');
    expect(screen.getByRole('tab', { name: 'Tools' })).toHaveAttribute('aria-selected', 'true');
    expect(tools).toHaveTextContent('search');
    // Two of three case runs have steps: the table must not read as complete.
    expect(screen.getByTestId('run-analytics-coverage')).toHaveTextContent('Steps are recorded for 2 of 3 case run(s)');
  });

  it('shows the health of the calls and keeps the tab in the address', async () => {
    serve(usage());
    const router = open(ADDRESS);
    await userEvent.click(await screen.findByTestId('run-analytics-tab-health'));

    const health = await screen.findByTestId('run-analytics-health');
    expect(within(health).getByText('Tool call')).toBeInTheDocument();
    expect(health).toHaveTextContent('25%');
    expect(router.state.location.search).toMatchObject({ tab: 'health' });
  });

  it('says that the figures of a running run are not complete', async () => {
    serve(usage(), { ...RUN, status: 'running' });
    open(`${ADDRESS}?tab=tokens`);
    expect(await screen.findByTestId('run-analytics-partial')).toHaveTextContent('not complete');
    expect(screen.getByTestId('run-analytics-tokens')).toHaveTextContent('550');
  });

  it('shows the reason and no figure to a person without the analytics permission', async () => {
    serve(() => HttpResponse.json({ error: 'forbidden' }, { status: 403 }));
    open(ADDRESS);
    expect(await screen.findByTestId('run-analytics-gap')).toHaveTextContent('need the analytics permission');
    expect(screen.queryByTestId('run-analytics-users')).not.toBeInTheDocument();
  });

  it('returns with Back to the Runs list that opened it', async () => {
    serve(usage());
    const router = open('/agents/latest/00000042-0000-4000-8001-000000000000');
    await userEvent.click(await screen.findByRole('button', { name: 'editor' }));
    await screen.findByTestId('run-analytics-costs');
    // A tab is not a step of the history: one Back leaves the page.
    await userEvent.click(screen.getByTestId('run-analytics-tab-tokens'));
    await screen.findByTestId('run-analytics-tokens');

    router.history.back();
    expect(await screen.findByRole('button', { name: 'editor on runs' })).toBeInTheDocument();
  });

  it('has a button back to the Runs list for a page opened from a link', async () => {
    serve(usage());
    open(ADDRESS);
    await userEvent.click(await screen.findByTestId('run-analytics-back'));
    expect(await screen.findByRole('button', { name: 'editor on runs' })).toBeInTheDocument();
  });
});
