import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { RunScorecard } from './RunScorecard';

const BASE = '/api/v2';
const VERSIONS_GET = 'models.applications.versions.get';

function mock(options: { readonly permissions: readonly string[]; readonly status: string; readonly targetMet: boolean; readonly resultStatus?: string }): void {
  const run = { id: '9', dataset_id: '5', application_id: '00000042-0000-4000-8001-000000000000', status: options.status, execution_mode: 'predict_blocking', progress: { done: 1, total: 1 }, headline_score: 40, snapshot: { dimensions: { '3': { name: 'Helpfulness' } } } };
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(options.permissions.map((name) => ({ name, enabled: true }))),
    ),
    http.get(`${BASE}/elitea_core/eval_run/prompt_lib/:projectId/:runId`, () => HttpResponse.json(run)),
    http.get(`${BASE}/elitea_core/eval_results/prompt_lib/:projectId/:runId`, () =>
      HttpResponse.json({
        run, headline_score: 40, total: 1, offset: 0, unavailable: [],
        results: [{ id: 'r1', run_id: '9', dataset_case_id: '11', dimension_id: '3', status: options.resultStatus ?? 'ok', native_score: 2, normalized_score: 25, target_met: options.targetMet, evidence: {} }],
      }),
    ),
    http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })),
    http.get(`${BASE}/elitea_core/eval_runs/prompt_lib/:projectId`, () => HttpResponse.json({ rows: [], total: 0 })),
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('RunScorecard — Enhance with AI entry point', () => {
  it('offers Enhance on a finished run that missed a target, to someone who may start runs', async () => {
    mock({ permissions: [PERMISSIONS.evaluation.runRead, PERMISSIONS.evaluation.runCreate, VERSIONS_GET], status: 'finished', targetMet: false });
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);
    expect(await screen.findByTestId('run-enhance')).toBeInTheDocument();
    // The insights render in the same dialog.
    expect(await screen.findByTestId('run-efficiency')).toBeInTheDocument();
  });

  // The server enhances only scored misses, and the Analysis step lists only those.
  it('does not offer it for a miss on a result that was not scored', async () => {
    mock({ permissions: [PERMISSIONS.evaluation.runRead, PERMISSIONS.evaluation.runCreate, VERSIONS_GET], status: 'finished', targetMet: false, resultStatus: 'error' });
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);
    await screen.findByTestId('scorecard-headline');
    // The insights settle after the permissions, so the button had its chance to appear.
    await screen.findByTestId('run-consumption-gap');
    expect(screen.queryByTestId('run-enhance')).toBeNull();
  });

  it('does not offer it when every target was met', async () => {
    mock({ permissions: [PERMISSIONS.evaluation.runRead, PERMISSIONS.evaluation.runCreate, VERSIONS_GET], status: 'finished', targetMet: true });
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);
    await screen.findByTestId('scorecard-headline');
    expect(screen.queryByTestId('run-enhance')).toBeNull();
  });

  it('does not offer it to a reader, because it spends model tokens', async () => {
    mock({ permissions: [PERMISSIONS.evaluation.runRead], status: 'finished', targetMet: false });
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);
    await screen.findByTestId('scorecard-headline');
    expect(screen.queryByTestId('run-enhance')).toBeNull();
  });

  // The proposal quotes the pinned version's instructions, which the run permissions do not grant.
  it('does not offer it without the version read permission', async () => {
    mock({ permissions: [PERMISSIONS.evaluation.runRead, PERMISSIONS.evaluation.runCreate], status: 'finished', targetMet: false });
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);
    await screen.findByTestId('scorecard-headline');
    expect(screen.queryByTestId('run-enhance')).toBeNull();
  });

  // Issue 4158: the Analysis figures read these results, so half a run must not be analysed.
  it('does not offer it on results read while the run was still going', async () => {
    mock({ permissions: [PERMISSIONS.evaluation.runRead, PERMISSIONS.evaluation.runCreate, VERSIONS_GET], status: 'running', targetMet: false });
    server.use(
      http.get(`${BASE}/elitea_core/eval_run/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json({ id: '9', dataset_id: '5', status: 'finished', execution_mode: 'predict_blocking', progress: { done: 3, total: 3 }, headline_score: 40 }),
      ),
    );
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);
    await waitFor(() => expect(screen.getByTestId('scorecard-progress')).toHaveTextContent('3 of 3'));
    expect(screen.queryByTestId('run-enhance')).toBeNull();
  });

  it('moves the focus from a missed case to its result on the scorecard', async () => {
    mock({ permissions: [PERMISSIONS.evaluation.runRead, PERMISSIONS.evaluation.runCreate, VERSIONS_GET], status: 'finished', targetMet: false });
    server.use(
      http.post(`${BASE}/elitea_core/eval_run_enhance/prompt_lib/:projectId/:runId`, () => HttpResponse.json({ error: 'no answer' }, { status: 502 })),
    );
    const user = userEvent.setup();
    renderWithEvaluationProviders(<RunScorecard projectId={'00000001-0000-4000-8001-000000000000'} runId="9" onClose={() => undefined} />);
    await user.click(await screen.findByTestId('run-enhance'));
    await user.click(await screen.findByTestId('enhance-missed-open-r1'));
    await waitFor(() => expect(screen.getByTestId('scorecard-result-r1')).toHaveFocus());
  });
});
