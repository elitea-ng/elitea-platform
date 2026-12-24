/** The run menu and Export to Excel (issue 4144): who sees what, and what the file holds. */
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import JSZip from 'jszip';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { ANALYTICS, RUN, scorecardOf } from '../__tests__/runAnalyticsFixtures';
import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { EvaluationRunsView } from './EvaluationRunsView';

const BASE = '/api/v2';
let analyticsReads = 0;
/** The files the browser was given to save. */
let saved: Blob[] = [];

function serve(permissions: readonly string[], scorecard: unknown = scorecardOf()): void {
  const list = (rows: readonly unknown[]) => () => HttpResponse.json({ rows, total: rows.length });
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(permissions.map((name) => ({ name, enabled: true }))),
    ),
    http.get(`${BASE}/elitea_core/eval_runs/prompt_lib/:projectId`, list([RUN])),
    http.get(`${BASE}/elitea_core/eval_datasets/prompt_lib/:projectId`, list([])),
    http.get(`${BASE}/elitea_core/eval_dimensions/prompt_lib/:projectId`, list([])),
    http.get(`${BASE}/elitea_core/eval_suites/prompt_lib/:projectId`, list([])),
    http.get(`${BASE}/elitea_core/eval_results/prompt_lib/:projectId/:runId`, () => HttpResponse.json(scorecard as object)),
    http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => {
      analyticsReads += 1;
      return HttpResponse.json(ANALYTICS as object);
    }),
  );
}

async function openMenu(onOpenAnalytics = vi.fn()): Promise<typeof onOpenAnalytics> {
  renderWithEvaluationProviders(
    <EvaluationRunsView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000009-0000-4000-8001-000000000000'} onOpenAnalytics={onOpenAnalytics} />,
  );
  await userEvent.click(await screen.findByTestId('evaluation-run-menu-9'));
  return onOpenAnalytics;
}

async function savedSheets(): Promise<string> {
  await waitFor(() => expect(saved).toHaveLength(1));
  const zip = await JSZip.loadAsync((await saved[0]?.arrayBuffer()) ?? '');
  const parts = await Promise.all(zip.file(/xl\/.*\.xml$/).map((file) => file.async('string')));
  return parts.join('\n');
}

beforeEach(() => {
  analyticsReads = 0;
  saved = [];
  URL.createObjectURL = (blob: Blob) => {
    saved.push(blob);
    return 'blob:test/run';
  };
  URL.revokeObjectURL = () => undefined;
  configureGeneratedClient({ baseUrl: BASE });
});
const original = {
  createObjectURL: Object.getOwnPropertyDescriptor(URL, 'createObjectURL'),
  revokeObjectURL: Object.getOwnPropertyDescriptor(URL, 'revokeObjectURL'),
};
afterEach(() => {
  resetGeneratedClient();
  for (const [key, descriptor] of Object.entries(original)) {
    if (descriptor === undefined) Reflect.deleteProperty(URL, key);
    else Object.defineProperty(URL, key, descriptor);
  }
});

describe('the menu of a run', () => {
  it('opens the Analytics page for a person who may see the usage', async () => {
    serve([PERMISSIONS.evaluation.runRead, PERMISSIONS.analytics.view]);
    const open = await openMenu();
    await userEvent.click(await screen.findByTestId('evaluation-run-analytics-9'));
    expect(open).toHaveBeenCalledWith('9');
  });

  it('has no Analytics item without the analytics permission', async () => {
    serve([PERMISSIONS.evaluation.runRead]);
    await openMenu();
    expect(await screen.findByTestId('evaluation-run-export-9')).toBeInTheDocument();
    expect(screen.queryByTestId('evaluation-run-analytics-9')).not.toBeInTheDocument();
  });

  it('shows the verdict of the run on its row', async () => {
    serve([PERMISSIONS.evaluation.runRead]);
    await openMenu();
    expect(screen.getByTestId('evaluation-run-verdict-9')).toHaveTextContent('Warning');
  });
});

describe('Export to Excel', () => {
  it('saves the results and the usage, with a formula made text', async () => {
    serve([PERMISSIONS.evaluation.runRead, PERMISSIONS.analytics.view]);
    await openMenu();
    await userEvent.click(await screen.findByTestId('evaluation-run-export-9'));
    const sheets = await savedSheets();
    expect(sheets).toContain('&apos;=cmd|calc');
    expect(sheets).not.toContain('>=cmd');
    expect(sheets).toContain('>Ada<');
    expect(sheets).toContain('Usage by user');
  });

  it('holds no usage without the analytics permission, and does not ask for it', async () => {
    serve([PERMISSIONS.evaluation.runRead]);
    await openMenu();
    await userEvent.click(await screen.findByTestId('evaluation-run-export-9'));
    const sheets = await savedSheets();
    expect(analyticsReads).toBe(0);
    expect(sheets).not.toContain('Usage by user');
    expect(sheets).not.toContain('Ada');
    expect(sheets).toContain('need the analytics permission');
  });

  it('makes no file for a run with more results than one file holds', async () => {
    serve([PERMISSIONS.evaluation.runRead], { ...scorecardOf(), total: 2001 });
    await openMenu();
    await userEvent.click(await screen.findByTestId('evaluation-run-export-9'));
    expect(await screen.findByTestId('evaluation-run-export-error')).toHaveTextContent('too large for one Excel file');
    expect(saved).toHaveLength(0);
  });

  it('makes no file when the text of the run is too long', async () => {
    serve([PERMISSIONS.evaluation.runRead], scorecardOf(RUN, 'x'.repeat(20_000_001)));
    await openMenu();
    await userEvent.click(await screen.findByTestId('evaluation-run-export-9'));
    expect(await screen.findByTestId('evaluation-run-export-error')).toHaveTextContent('too large for one Excel file');
    expect(saved).toHaveLength(0);
  });
});
