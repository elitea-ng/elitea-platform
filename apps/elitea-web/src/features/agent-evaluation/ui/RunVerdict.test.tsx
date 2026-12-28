import { screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { EvalRunSummary } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { RUN } from '../__tests__/runAnalyticsFixtures';
import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { EvaluationRunRow } from './EvaluationRunRow';
import { RunScorecard } from './RunScorecard';
import { RunVerdict } from './RunVerdict';

function show(summary: Partial<EvalRunSummary>): void {
  renderWithEvaluationProviders(<RunVerdict run={{ ...RUN, summary: { ...RUN.summary, ...summary } as EvalRunSummary }} testId="v" />);
}

describe('RunVerdict', () => {
  it('states the verdict in a word, the reason and the four counts', () => {
    show({});
    expect(screen.getByTestId('v-label')).toHaveTextContent('Warning');
    expect(screen.getByTestId('v-reason')).toHaveTextContent('1 of 1 target(s) missed');
    expect(screen.getByTestId('v')).toHaveTextContent('Cases 3');
    expect(screen.getByTestId('v-met')).toHaveTextContent('Met all targets 0');
    expect(screen.getByTestId('v-missed')).toHaveTextContent('Missed 3');
    expect(screen.getByTestId('v-errors')).toHaveTextContent('Errors 0');
    expect(screen.queryByTestId('v-unscored')).not.toBeInTheDocument();
  });

  it.each([
    ['evaluation.verdict_passed', 'Passed'],
    ['evaluation.verdict_failed', 'Failed'],
    ['evaluation.verdict_none', 'No verdict'],
    // A verdict from a newer server is not a pass.
    ['evaluation.verdict_from_the_future', 'No verdict'],
  ])('reads %s as %s', (verdict, label) => {
    show({ verdict, reasons: [] });
    expect(screen.getByTestId('v-label')).toHaveTextContent(label);
  });

  it('gives every reason, and names the cases without a score', () => {
    show({
      verdict: 'evaluation.verdict_failed',
      reasons: ['evaluation.verdict_reason_score_low', 'evaluation.verdict_reason_limit_reached', 'evaluation.unknown_code'],
      unscored: 2,
    });
    expect(screen.getByTestId('v-reason')).toHaveTextContent(
      /^The score is below 50 · The run reached its limit before every case was scored$/,
    );
    expect(screen.getByTestId('v-unscored')).toHaveTextContent('Not scored 2');
  });

  it('shows nothing when the server sent no summary', () => {
    const { summary: _summary, ...run } = RUN;
    renderWithEvaluationProviders(<RunVerdict run={run} testId="v" />);
    expect(screen.queryByTestId('v')).not.toBeInTheDocument();
  });
});

const PASSED = {
  ...RUN.summary,
  verdict: 'evaluation.verdict_passed',
  reasons: [],
  met_all_targets: 3,
  missed: 0,
  targets_missed: 0,
} as EvalRunSummary;

/** The verdict is about the scores; the comparison and the limits are about time and use. Each says its own fact. */
describe('the verdict beside the other judgements of a run', () => {
  const BASE = '/api/v2';
  beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
  afterEach(() => resetGeneratedClient());

  it('stays Passed on a run that is slower than its reference, and the comparison keeps its own words', async () => {
    const current = { ...RUN, headline_score: 90, summary: PASSED };
    const previous = { ...RUN, id: '8' };
    const card = (run: typeof RUN, latency: number) => ({
      run,
      results: ['11', '12'].map((id) => ({
        id: `${run.id}-${id}`,
        run_id: run.id,
        dataset_case_id: id,
        dimension_id: '3',
        status: 'ok',
        native_score: 5,
        normalized_score: 90,
        target_met: true,
        evidence: { agent_latency_ms: latency },
      })),
      headline_score: 90,
      total: 2,
      offset: 0,
      unavailable: [],
    });
    server.use(
      http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () => HttpResponse.json([])),
      http.get(`${BASE}/elitea_core/eval_run/prompt_lib/:projectId/:runId`, () => HttpResponse.json(current)),
      http.get(`${BASE}/elitea_core/eval_runs/prompt_lib/:projectId`, () => HttpResponse.json({ rows: [previous], total: 1 })),
      http.get(`${BASE}/elitea_core/eval_results/prompt_lib/:projectId/:runId`, ({ params }) =>
        HttpResponse.json(params['runId'] === '9' ? card(current, 40_000) : card(previous, 2_000)),
      ),
      http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json({ error: 'forbidden' }, { status: 403 }),
      ),
    );
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);

    await waitFor(() => expect(screen.getByTestId('run-comparison-slower')).toHaveTextContent('Slower than reference'));
    expect(screen.getByTestId('scorecard-verdict-label')).toHaveTextContent('Passed');
    expect(screen.getByTestId('run-comparison-verdict-p50')).toHaveTextContent('Worse');
    expect(screen.getByTestId('run-comparison')).not.toHaveTextContent(/Passed|Warning|Failed/);
  });

  it('keeps the note of a limit that was only reported on a row that passed', () => {
    renderWithEvaluationProviders(
      <EvaluationRunRow
        run={{ ...RUN, summary: PASSED, limit_reached: 'cost' }}
        canStop={false}
        isExporting={false}
        onOpenScorecard={() => undefined}
        onStop={() => undefined}
        onExport={() => undefined}
        onOpenAnalytics={undefined}
      />,
    );
    expect(screen.getByTestId('evaluation-run-verdict-9-label')).toHaveTextContent('Passed');
    expect(screen.getByTestId('evaluation-run-limit-9')).toHaveTextContent('Run cost limit reached');
  });
});
