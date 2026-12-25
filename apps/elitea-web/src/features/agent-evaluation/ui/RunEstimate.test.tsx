/**
 * The run form's estimate and remaining budget (issue 4136), through the form
 * a person fills in. The rule under test in every case: a figure is shown only
 * when something measured it, and what is unknown is said, never printed as 0.
 */
import { useState, type ReactNode } from 'react';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, delay, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { AnalyticsEvaluationRun, EvalRun } from '@/shared/api/generated/model';
import { formatSmallUsd as usd } from '@/shared/lib/money';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import type { EvalDimension } from '../model/types';
import { RunEstimatePanel } from './RunEstimatePanel';
import { RunStartForm } from './RunStartForm';

const BASE = '/api/v2';

function run(id: string, overrides: Partial<EvalRun> = {}): EvalRun {
  return {
    id,
    dataset_id: '5',
    application_version_id: '00000009-0000-4000-8001-000000000000',
    status: 'finished',
    execution_mode: 'predict_blocking',
    progress: { done: 2, total: 2 },
    headline_score: 75,
    snapshot: { bindings: [{ dimension_id: '3', engine: 'ai' }] },
    ...overrides,
  };
}

function dimension(id: string, engine: 'ai' | 'human'): EvalDimension {
  return {
    id,
    name: `dimension ${id}`,
    description: '',
    tier: 'project',
    application_id: null,
    allowed_engines: [engine],
    scale_type: 'continuous',
    scale_min: 0,
    scale_max: 100,
    polarity: 'higher_better',
    default_weight: 1,
    default_target: null,
    default_target_operator: '',
    code: '',
    return_contract: '',
  };
}

type Totals = NonNullable<AnalyticsEvaluationRun['totals']>;

function usage(overrides: Partial<Totals> = {}): Totals {
  return {
    llm_calls: 4,
    prompt_tokens: 900,
    completion_tokens: 100,
    total_tokens: 1000,
    errors: 0,
    avg_duration_ms: 10,
    unpriced_calls: 0,
    total_cost: 0.06,
    ...overrides,
  };
}

/** The usage of each run by id; a run left out answers "not recorded". */
function mockUsage(byRun: Readonly<Record<string, Totals>>, settlements: Readonly<Record<string, unknown>> = {}): string[] {
  const asked: string[] = [];
  server.use(
    http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, ({ params }) => {
      const id = String(params['runId']);
      asked.push(id);
      const totals = byRun[id];
      return HttpResponse.json({
        run_id: id,
        available: totals !== undefined,
        ...(totals === undefined ? { unavailable_reason: 'log_pruned' } : { totals, settlement: settlements[id] }),
      });
    }),
  );
  return asked;
}

const BUDGET = {
  project_id: '00000001-0000-4000-8001-000000000000',
  budget_period: 'monthly',
  can_see_amounts: true,
  limit_source: 'explicit',
  monthly_limit: 300,
  effective_limit: 300,
  enabled: true,
  spend: 1.38,
  spend_available: true,
  remaining: 298.62,
  percent_used: 0.5,
  warning_pct: 80,
  warning_active: false,
};

function mockBudget(body: Record<string, unknown>, status = 200): void {
  server.use(
    http.get(`${BASE}/elitea_core/project_budget/prompt_lib/:projectId/budget`, () => HttpResponse.json(body, { status })),
  );
}

function renderForm(runs: readonly EvalRun[]): void {
  renderWithEvaluationProviders(
    <RunStartForm
      projectId={'00000001-0000-4000-8001-000000000000'}
      runs={runs}
      datasets={[
        {
          id: '5',
          name: 'Support',
          description: '',
          application_id: null,
          is_shared: false,
          case_count: 5,
          active_case_count: 3,
        },
      ]}
      dimensions={[dimension('3', 'ai'), dimension('4', 'ai'), dimension('7', 'human')]}
      suites={[]}
      applicationId={'00000042-0000-4000-8001-000000000000'}
      applicationVersionId={'00000009-0000-4000-8001-000000000000'}
      isStarting={false}
      error={undefined}
      onStart={() => undefined}
    />,
  );
}

async function fillForm(): Promise<void> {
  await userEvent.click(screen.getByRole('combobox', { name: 'Dataset' }));
  await userEvent.click(await screen.findByRole('option', { name: 'Support' }));
  await userEvent.click(screen.getByTestId('run-dimension-3'));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  mockBudget(BUDGET);
});
afterEach(() => resetGeneratedClient());

describe('the run estimate', () => {
  it('scales the newest comparable run to the cases to run and says what it is based on', async () => {
    mockUsage({ '114': usage(), '113': usage({ total_cost: 0.04, total_tokens: 800 }) });
    renderForm([run('114'), run('113')]);
    // Nothing to estimate before the form says what would run.
    expect(screen.queryByTestId('run-estimate-none')).toBeNull();
    await fillForm();

    // 2 cases cost $0.06, so the 3 active cases (of 5) cost $0.09; the older run gives the low end.
    expect(await screen.findByTestId('run-estimate-cost')).toHaveTextContent(`Estimated ${usd(0.09)} · Range ${usd(0.06)}–${usd(0.09)} over 2 runs`);
    expect(screen.getByTestId('run-estimate-tokens')).toHaveTextContent(/Estimated 1,500 tokens · Range 1,200–1,500 over 2 runs/);
    expect(screen.getByTestId('run-estimate-basis')).toHaveTextContent(
      '3 case(s) · based on run 114 · agent + judge',
    );
    expect(screen.queryByTestId('run-budget-over')).toBeNull();
  });

  it('leaves a run with an unknown cost out of the cost range and its count', async () => {
    mockUsage({ '114': usage(), '113': usage({ total_cost: 0.04 }), '112': usage({ total_cost: 0.01, unpriced_calls: 1 }) });
    renderForm([run('114'), run('113'), run('112')]);
    await fillForm();
    expect(await screen.findByTestId('run-estimate-cost')).toHaveTextContent(
      `Range ${usd(0.06)}–${usd(0.09)} over 2 runs`,
    );
  });

  // Issue 4142: the form and the scorecard of the same run give one cost.
  it('uses the billed cost of a settled run, and leaves unsettled runs out of the range', async () => {
    const calls = { expected_calls: 4, billed_calls: 4 };
    mockUsage(
      { '9': usage(), '8': usage(), '7': usage({ total_cost: 9 }) },
      {
        '9': { state: 'evaluation.cost_settled', billed_nano_usd: 40_000_000, ...calls },
        '8': { state: 'evaluation.cost_settled', billed_nano_usd: 80_000_000, ...calls },
        '7': { state: 'evaluation.cost_unknown', reason: 'evaluation.cost_rows_missing', ...calls },
      },
    );
    renderForm([run('9'), run('8'), run('7')]);
    await fillForm();
    // Two cases cost 0.04 USD; the form would run three.
    await waitFor(() => expect(screen.getByTestId('run-estimate-cost')).toHaveTextContent(`Estimated ${usd(0.06)}`));
    expect(screen.getByTestId('run-estimate-cost')).toHaveTextContent('over 2 runs');
  });

  it.each([
    [{ state: 'evaluation.cost_settling' }, 'Unknown until the billed cost of run 9 is settled'],
    [{ state: 'evaluation.cost_unknown', reason: 'evaluation.cost_calls_missing' }, 'The billed cost of run 9 is unknown'],
    [{ state: 'evaluation.cost_unknown', reason: 'evaluation.cost_unpriced' }, 'made a model call that has no price'],
  ])('gives no cost for a basis run whose billed cost is %o', async (settlement, text) => {
    mockUsage({ '9': usage() }, { '9': { expected_calls: 4, billed_calls: 1, ...settlement } });
    renderForm([run('9')]);
    await fillForm();
    await waitFor(() => expect(screen.getByTestId('run-estimate-cost')).toHaveTextContent(text));
    expect(screen.getByTestId('run-estimate-cost')).not.toHaveTextContent('$');
    expect(screen.getByTestId('run-estimate-tokens')).toHaveTextContent('1,500 tokens');
  });

  it('shows no range from one run', async () => {
    mockUsage({ '114': usage() });
    renderForm([run('114', { application_version_id: '00000008-0000-4000-8001-000000000000' })]);
    await fillForm();
    expect(await screen.findByTestId('run-estimate-cost')).toHaveTextContent(`Estimated ${usd(0.09)}`);
    expect(screen.getByTestId('run-estimate-cost')).not.toHaveTextContent('Range');
    expect(screen.getByTestId('run-estimate-basis')).toHaveTextContent('another version of the agent');
  });

  it('gives no estimate, and asks for no usage, when no run did the same work', async () => {
    const asked = mockUsage({});
    renderForm([
      run('1', { dataset_id: '6' }),
      run('2', { execution_mode: 'runtime_plane' }),
      run('3', { status: 'errored' }),
      run('4', { snapshot: { bindings: [{ dimension_id: '4', engine: 'ai' }] } }),
    ]);
    await fillForm();
    expect(await screen.findByTestId('run-estimate-none')).toHaveTextContent('No estimate is available');
    expect(screen.queryByTestId('run-estimate-cost')).toBeNull();
    expect(asked).toEqual([]);
  });

  // A person's scoring makes no model call, so it does not change the cost.
  it('ignores human dimensions when it looks for a comparable run', async () => {
    mockUsage({ '114': usage() });
    renderForm([run('114')]);
    await fillForm();
    await userEvent.click(screen.getByTestId('run-dimension-7'));
    expect(await screen.findByTestId('run-estimate-cost')).toHaveTextContent(`Estimated ${usd(0.09)}`);
  });

  it.each([
    ['no call has a price', { total_cost: undefined, unpriced_calls: 4 }],
    ['one call has no price', { total_cost: 0.01, unpriced_calls: 1 }],
  ])('calls the cost Unknown when %s, and keeps the tokens', async (_name, totals) => {
    const { total_cost: _dropped, ...rest } = usage();
    mockUsage({ '114': { ...rest, ...totals } });
    renderForm([run('114')]);
    await fillForm();
    expect(await screen.findByTestId('run-estimate-cost')).toHaveTextContent('Estimated cost: Unknown');
    expect(screen.getByTestId('run-estimate-cost')).not.toHaveTextContent('$');
    expect(screen.getByTestId('run-estimate-tokens')).toHaveTextContent('1,500 tokens');
  });

  it('says when the usage was not recorded', async () => {
    mockUsage({});
    renderForm([run('114')]);
    await fillForm();
    expect(await screen.findByTestId('run-estimate-none')).toHaveTextContent('was not recorded');
  });

  it('names the missing permission when the usage is refused', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json({ error: 'forbidden' }, { status: 403 }),
      ),
    );
    renderForm([run('114')]);
    await fillForm();
    expect(await screen.findByTestId('run-estimate-none')).toHaveTextContent('needs the analytics permission');
  });
});

describe('the remaining project budget', () => {
  it('shows what is left', async () => {
    renderForm([]);
    expect(await screen.findByTestId('run-budget-remaining')).toHaveTextContent(`Remaining project budget: ${usd(298.62)}`);
    expect(screen.queryByTestId('run-budget-over')).toBeNull();
  });

  it('says that the estimate is over what is left', async () => {
    mockBudget({ ...BUDGET, remaining: 0.05 });
    mockUsage({ '114': usage() });
    renderForm([run('114')]);
    await fillForm();
    expect(await screen.findByTestId('run-budget-over')).toHaveTextContent(
      'The estimate is over the remaining monthly budget.',
    );
  });

  it('says that a used-up budget refuses the run, also with no estimate', async () => {
    mockBudget({ ...BUDGET, spend: 594, remaining: 0, percent_used: 198 });
    renderForm([]);
    expect(await screen.findByTestId('run-budget-remaining')).toHaveTextContent(usd(0));
    expect(screen.getByTestId('run-budget-over')).toHaveTextContent('used up');
  });

  // The server derives remaining = limit from a spend it does not have.
  it('does not read an unrecorded spend as a full budget', async () => {
    mockBudget({ ...BUDGET, spend: 0, spend_available: false, remaining: 300, percent_used: 0 });
    renderForm([]);
    expect(await screen.findByTestId('run-budget-remaining')).toHaveTextContent('Unknown');
    expect(screen.getByTestId('run-budget-remaining')).not.toHaveTextContent('300');
  });

  it('says that an unlimited or not enforced budget has no limit', async () => {
    mockBudget({ ...BUDGET, limit_source: 'unlimited', enabled: false, effective_limit: null, remaining: null });
    renderForm([]);
    expect(await screen.findByTestId('run-budget-remaining')).toHaveTextContent('No monthly project budget is enforced');
  });

  // The count of ended runs is part of the query key: the line must not blink off with it.
  it('keeps the warning while the budget is read again after a run ends', async () => {
    let reads = 0;
    server.use(
      http.get(`${BASE}/elitea_core/project_budget/prompt_lib/:projectId/budget`, async () => {
        reads += 1;
        if (reads > 1) await delay('infinite');
        return HttpResponse.json({ ...BUDGET, remaining: 0 });
      }),
    );
    function Harness(): ReactNode {
      const [runs, setRuns] = useState([run('114', { status: 'running' })]);
      return (
        <>
          <button type="button" onClick={() => setRuns([run('114')])}>
            end
          </button>
          <RunEstimatePanel projectId={'00000001-0000-4000-8001-000000000000'} runs={runs} request={undefined} />
        </>
      );
    }
    renderWithEvaluationProviders(<Harness />);
    await screen.findByTestId('run-budget-over');
    await userEvent.click(screen.getByRole('button', { name: 'end' }));
    await waitFor(() => expect(reads).toBe(2));
    expect(screen.getByTestId('run-budget-over')).toHaveTextContent('used up');
  });

  it('says when the budget could not be read', async () => {
    mockBudget({ error: 'down' }, 500);
    renderForm([]);
    expect(await screen.findByTestId('run-budget-remaining')).toHaveTextContent('could not be read');
  });

  it.each([
    ['the read is refused', { error: 'forbidden' }, 403],
    ['the amounts are redacted', { ...BUDGET, can_see_amounts: false, remaining: undefined, spend: undefined }, 200],
  ])('shows no line when %s', async (_name, body, status) => {
    let answered = false;
    server.use(
      http.get(`${BASE}/elitea_core/project_budget/prompt_lib/:projectId/budget`, () => {
        answered = true;
        return HttpResponse.json(body, { status });
      }),
    );
    renderForm([]);
    await waitFor(() => expect(answered).toBe(true));
    await fillForm();
    expect(screen.queryByTestId('run-budget-remaining')).toBeNull();
    expect(screen.queryByTestId('run-budget-over')).toBeNull();
  });
});
