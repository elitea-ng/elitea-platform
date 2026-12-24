/**
 * Agent Evaluation correctness on the runs view: what a scorecard and a run row
 * say (issues 4128 interim, 4132, 4141, 4143, 4146, 4165).
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { EvaluationRunsView } from './EvaluationRunsView';

const BASE = '/api/v2';

const PERMISSION_NAMES = [
  PERMISSIONS.evaluation.runRead,
  PERMISSIONS.evaluation.runCreate,
  PERMISSIONS.evaluation.datasetRead,
  PERMISSIONS.evaluation.dimensionRead,
];

function runRow(overrides: Record<string, unknown> = {}) {
  return {
    id: '9',
    dataset_id: '5',
    status: 'finished',
    execution_mode: 'predict_blocking',
    trigger_type: 'on_demand',
    progress: { done: 3, total: 3 },
    headline_score: 66.67,
    ...overrides,
  };
}

function dimensionRow(overrides: Record<string, unknown> = {}) {
  return {
    id: '3',
    name: 'Helpfulness',
    description: 'Does it help?',
    tier: 'project',
    application_id: null,
    allowed_engines: ['ai'],
    scale_type: 'continuous',
    scale_min: 0,
    scale_max: 100,
    polarity: 'higher_better',
    default_weight: 1,
    default_target: null,
    default_target_operator: '',
    code: '',
    return_contract: '',
    ...overrides,
  };
}

function mockReads(options: { readonly runs?: readonly unknown[]; readonly dimensions?: readonly unknown[] }): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(PERMISSION_NAMES.map((name) => ({ name, enabled: true }))),
    ),
    http.get(`${BASE}/elitea_core/eval_runs/prompt_lib/:projectId`, () =>
      HttpResponse.json({ rows: options.runs ?? [], total: (options.runs ?? []).length }),
    ),
    http.get(`${BASE}/elitea_core/eval_datasets/prompt_lib/:projectId`, () =>
      HttpResponse.json({ rows: [], total: 0 }),
    ),
    http.get(`${BASE}/elitea_core/eval_dimensions/prompt_lib/:projectId`, () =>
      HttpResponse.json({ rows: options.dimensions ?? [], total: (options.dimensions ?? []).length }),
    ),
  );
}

function result(id: string, overrides: Record<string, unknown>) {
  return {
    id,
    run_id: '9',
    dataset_case_id: '10',
    dimension_id: '3',
    status: 'ok',
    native_score: 100,
    normalized_score: 100,
    target_met: true,
    verdict: { score: 100, reason: 'right capital' },
    evidence: { input: 'q', output: 'a' },
    ...overrides,
  };
}

function snapshot(extra: Record<string, unknown> = {}) {
  return {
    dimensions: { '3': { name: 'correct capital' }, '4': { name: 'answer is in French' } },
    bindings: [
      { dimension_id: '3', engine: 'ai', weight: 4, target: 70, target_operator: '>=' },
      { dimension_id: '4', engine: 'ai', weight: 2, target: 70, target_operator: '>=' },
    ],
    ...extra,
  };
}

function mockScorecard(run: Record<string, unknown>, results: readonly unknown[]): void {
  server.use(
    http.get(`${BASE}/elitea_core/eval_results/prompt_lib/:projectId/:runId`, () =>
      HttpResponse.json({
        run,
        results,
        headline_score: run['headline_score'],
        total: results.length,
        offset: 0,
        unavailable: [],
      }),
    ),
  );
}

async function openScorecard(): Promise<void> {
  renderWithEvaluationProviders(<EvaluationRunsView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000009-0000-4000-8001-000000000000'} />);
  await userEvent.click(await screen.findByTestId('evaluation-run-open-9'));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/eval_suites/prompt_lib/:projectId`, () => HttpResponse.json({ rows: [], total: 0 })),
  );
});
afterEach(() => resetGeneratedClient());

describe('the scorecard names each result and says Met or Missed (issue 4141)', () => {
  it('shows the dimension of each result, its verdict against the target, and a per-dimension table', async () => {
    const run = runRow({ snapshot: snapshot() });
    mockReads({ runs: [run] });
    mockScorecard(run, [
      result('1', { dimension_id: '3' }),
      result('2', {
        dimension_id: '4',
        native_score: 0,
        normalized_score: 0,
        target_met: false,
        verdict: { score: 0, reason: 'in English' },
      }),
      result('3', {
        dimension_id: '4',
        dataset_case_id: '11',
        native_score: 0,
        normalized_score: 0,
        target_met: false,
      }),
    ]);
    await openScorecard();

    const met = await screen.findByTestId('scorecard-result-1');
    expect(met).toHaveTextContent('correct capital');
    expect(screen.getByTestId('scorecard-result-target-1')).toHaveTextContent('Met');
    const missed = screen.getByTestId('scorecard-result-2');
    expect(missed).toHaveTextContent('answer is in French');
    expect(screen.getByTestId('scorecard-result-target-2')).toHaveTextContent('Missed');
    // "Missed" must not be inferred for a result that has no decision.
    expect(screen.getByTestId('scorecard-dimension-4')).toHaveTextContent('answer is in French');
    expect(screen.getByTestId('scorecard-dimension-4')).toHaveTextContent('>= 70');
    expect(screen.getByTestId('scorecard-dimension-4')).toHaveTextContent('0/2');
    expect(screen.getByTestId('scorecard-dimension-3')).toHaveTextContent('1/1');
  });

  it('draws no Met or Missed for a result that was not scored or has no target', async () => {
    const run = runRow({ snapshot: snapshot() });
    mockReads({ runs: [run] });
    mockScorecard(run, [
      result('1', {
        status: 'error',
        normalized_score: null,
        native_score: null,
        target_met: null,
        verdict: { error: 'boom' },
      }),
      result('2', { target_met: null }),
    ]);
    await openScorecard();

    await screen.findByTestId('scorecard-result-1');
    expect(screen.queryByTestId('scorecard-result-target-1')).not.toBeInTheDocument();
    expect(screen.queryByTestId('scorecard-result-target-2')).not.toBeInTheDocument();
  });
});

describe('the scorecard says which rule made the headline (issue 4146)', () => {
  it('says a new run is weighted', async () => {
    const run = runRow({ snapshot: snapshot({ headline_rule: 'weighted_per_case' }), headline_score: 71.43 });
    mockReads({ runs: [run] });
    mockScorecard(run, [result('1', {})]);
    await openScorecard();

    expect(await screen.findByTestId('scorecard-headline-rule')).toHaveTextContent('Weighted by the dimension weights');
  });

  it('says an earlier run keeps the plain mean', async () => {
    const run = runRow({ snapshot: snapshot() });
    mockReads({ runs: [run] });
    mockScorecard(run, [result('1', {})]);
    await openScorecard();

    expect(await screen.findByTestId('scorecard-headline-rule')).toHaveTextContent('plain mean of every score');
  });
});

describe('a case that ended at a limit is not worded as a failure (issue 4165)', () => {
  it('reads as ended at the limit, with no cancelled run', async () => {
    const run = runRow({ snapshot: snapshot() });
    mockReads({ runs: [run] });
    mockScorecard(run, [
      result('1', {
        status: 'error',
        normalized_score: null,
        native_score: null,
        target_met: null,
        verdict: {
          error:
            'the case ended at its time limit (15s): the agent did not finish within it; the case was not scored, and the run went on',
          limit: 'time',
        },
      }),
    ]);
    await openScorecard();

    const row = await screen.findByTestId('scorecard-result-1');
    expect(row).toHaveTextContent('Not scored (ended at the time limit)');
    expect(row).not.toHaveTextContent('(error)');
    expect(row).not.toHaveTextContent('cancelled');
  });

  it('names the budget when the gateway refused the call', async () => {
    const run = runRow({ status: 'errored', snapshot: snapshot() });
    mockReads({ runs: [run] });
    mockScorecard(run, [
      result('1', {
        status: 'error',
        normalized_score: null,
        native_score: null,
        target_met: null,
        verdict: { error: "the project's monthly budget is used up", limit: 'budget' },
      }),
    ]);
    await openScorecard();

    expect(await screen.findByTestId('scorecard-result-1')).toHaveTextContent('the project budget is used up');
  });
});

describe('the run row (issues 4132 and 4143)', () => {
  it('says a scheduled run was scheduled, and an on-demand run was started by a person', async () => {
    mockReads({
      runs: [runRow({ id: '9', trigger_type: 'offline_batch' }), runRow({ id: '8', trigger_type: 'on_demand' })],
    });
    renderWithEvaluationProviders(<EvaluationRunsView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000009-0000-4000-8001-000000000000'} />);

    expect(await screen.findByTestId('evaluation-run-trigger-9')).toHaveTextContent('Scheduled');
    expect(screen.getByTestId('evaluation-run-trigger-9')).toHaveAttribute(
      'title',
      'Started by the scheduled evaluation',
    );
    expect(screen.getByTestId('evaluation-run-trigger-8')).toHaveTextContent('On demand');
  });

  it('says a cost limit could not be checked, and not that it was within', async () => {
    mockReads({ runs: [runRow({ limit_unchecked: 'cost' })] });
    renderWithEvaluationProviders(<EvaluationRunsView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000009-0000-4000-8001-000000000000'} />);

    expect(await screen.findByTestId('evaluation-run-limit-unchecked-9')).toHaveTextContent(
      'no price in the catalogue',
    );
    expect(screen.queryByTestId('evaluation-run-limit-9')).not.toBeInTheDocument();
  });
});

function mockSandbox(languages: string[]): void {
  server.use(
    http.get('/api/v2/elitea_core/runtime_capabilities', () =>
      HttpResponse.json({ worker: 'rust', internal_tools: {}, hidden_toolkit_types: [], code_sandbox_languages: languages }),
    ),
  );
}

describe('the run form and the Code engine (issue 4128)', () => {
  const dimensions = [
    dimensionRow({ id: '3', name: 'capital-judge' }),
    dimensionRow({ id: '7', name: 'marker-code', allowed_engines: ['code'] }),
  ];

  it('names the dimension and the reason, and does not offer it, where there is no code sandbox', async () => {
    mockSandbox([]);
    mockReads({ dimensions });
    renderWithEvaluationProviders(<EvaluationRunsView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000009-0000-4000-8001-000000000000'} />);

    const note = await screen.findByTestId('run-unscored-dimensions');
    expect(note).toHaveTextContent('marker-code');
    expect(note).toHaveTextContent('no code sandbox');
    expect(await screen.findByTestId('run-dimension-3')).toBeInTheDocument();
    expect(screen.queryByTestId('run-dimension-7')).not.toBeInTheDocument();
  });

  it('offers the Code dimension and leaves no note where the sandbox serves Python', async () => {
    mockSandbox(['python']);
    mockReads({ dimensions });
    renderWithEvaluationProviders(<EvaluationRunsView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000009-0000-4000-8001-000000000000'} />);

    expect(await screen.findByTestId('run-dimension-7')).toBeInTheDocument();
    expect(screen.queryByTestId('run-unscored-dimensions')).not.toBeInTheDocument();
  });
});
