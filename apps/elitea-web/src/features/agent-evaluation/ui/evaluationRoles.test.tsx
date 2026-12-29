/**
 * The Evaluation tab takes its spacing from the scale and its colours from the
 * theme roles (ADR-0062 stage 4): the library, the datasets with the release
 * gate, the start of a run, the cards of a scorecard, the human score and the
 * steps of Enhance with AI.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { EvalRun, EvalRunResult, EvalScorecard } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { EMPTY_SUITE_FORM } from '../lib/suiteForm';
import { DEFAULT_DIMENSION_FORM, EVAL_ENGINE, EVAL_POLARITY, EVAL_SCALE_TYPE, EVAL_TIER, type EvalDimension } from '../model/types';
import { DimensionEditorFields } from './DimensionEditorFields';
import { DimensionRow } from './DimensionRow';
import { EnhanceReview } from './EnhanceReview';
import { CaseStep } from './EnhanceSteps';
import { EnhanceWithAi } from './EnhanceWizard';
import { EvaluationDatasetsView } from './EvaluationDatasetsView';
import { EvaluationLibraryView } from './EvaluationLibraryView';
import { EvaluationPanel } from './EvaluationPanel';
import { EvaluationRunsView } from './EvaluationRunsView';
import { HumanScoreCell } from './HumanScoreCell';
import { RunInsights } from './RunInsights';
import { RunStartForm } from './RunStartForm';
import { SuiteRuntimeControls } from './SuiteRuntimeControls';

const CORE = '/api/v2/elitea_core';
const PROJECT = '00000001-0000-4000-8001-000000000000';
const AGENT = '00000042-0000-4000-8001-000000000000';

const styleOf = (element: Element | null | undefined): CSSStyleDeclaration => getComputedStyle(element as Element);
/** Read from the rule: jsdom does not give the sides of a `padding` or `margin` that is a `calc()`. */
const expectRule = (element: Element | null | undefined, rule: string): void => expect(rulesOf(element as Element)).toContain(rule);
const DANGER = 'color: var(--el-palette-role-danger);';

const dimension: EvalDimension = {
  id: '3',
  name: 'Tone',
  description: 'Is it polite?',
  tier: EVAL_TIER.project,
  application_id: null,
  allowed_engines: [EVAL_ENGINE.ai],
  scale_type: EVAL_SCALE_TYPE.ordinal,
  scale_min: 1,
  scale_max: 5,
  polarity: EVAL_POLARITY.higherBetter,
  default_weight: 1,
  default_target: 4,
  default_target_operator: '>=',
  code: '',
  return_contract: '',
};
const dataset = { id: '5', name: 'Invoices', description: '', application_id: null, is_shared: false, case_count: 2, active_case_count: 1 };
const datasetCase = (id: string, excluded: boolean) => ({
  id, dataset_id: '5', input: `question ${id}`, variables: {}, expected_output: null, source_type: 'manual', order_index: Number(id), excluded,
});
const gate = {
  application_id: AGENT, dataset_id: '5', release_gate: true, regression: false, reevaluate_every_days: 30, dataset_missing: false,
  updated_at: '2026-12-20T10:00:00Z', criteria: [{ dimension_id: '3', kind: 'threshold', min_score: 80 }],
};

const list = (rows: readonly unknown[]) => () => HttpResponse.json({ rows, total: rows.length });

/** Every list the tab reads, with every evaluation permission. */
function mockServer(): void {
  server.use(
    http.get('/api/v2/auth/permissions/prompt_lib/:projectId', () =>
      HttpResponse.json(Object.values(PERMISSIONS.evaluation).map((name) => ({ name, enabled: true }))),
    ),
    http.get(`${CORE}/eval_dimensions/prompt_lib/:projectId`, list([dimension])),
    http.get(`${CORE}/eval_datasets/prompt_lib/:projectId`, list([dataset])),
    http.get(`${CORE}/eval_dataset/prompt_lib/:projectId/:datasetId`, () =>
      HttpResponse.json({ ...dataset, cases: [datasetCase('11', false), datasetCase('12', true)], cases_truncated: false }),
    ),
    http.get(`${CORE}/release_gate_suites/prompt_lib/:projectId/:applicationId`, list([gate])),
    http.get(`${CORE}/eval_runs/prompt_lib/:projectId`, list([])),
    http.get(`${CORE}/eval_suites/prompt_lib/:projectId`, list([])),
    http.get(`${CORE}/eval_human_scores/prompt_lib/:projectId/:runId`, list([])),
    http.get(`${CORE}/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json({ run_id: '9', available: true })),
  );
}

const run: EvalRun = {
  id: '9', dataset_id: '5', application_id: AGENT, status: 'finished', execution_mode: 'runtime_plane',
  progress: { done: 1, total: 1 }, headline_score: 25, created_at: '2026-12-24T10:00:00Z',
};
const missed: EvalRunResult = {
  id: '1', run_id: '9', dataset_case_id: '11', dimension_id: '3', status: 'ok', native_score: 2, normalized_score: 25, target_met: false,
  evidence: {
    input: 'question 11',
    agent_latency_ms: 1000,
    trajectory: { steps: 1, model_calls: 1, tool_calls: 0, tool_errors: 0, retries: 0, tools: [], truncated: false, items: [{ seq: 1, kind: 'model_call', name: '', duration_ms: 40 }] },
  },
};
const scorecard: EvalScorecard = { run, results: [missed], headline_score: 25, total: 1, offset: 0, unavailable: [] };

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  mockServer();
});
afterEach(() => resetGeneratedClient());

describe('the library of dimensions', () => {
  it('has the scale under the tabs and between its rows', async () => {
    renderWithEvaluationProviders(<EvaluationPanel projectId={PROJECT} applicationId={AGENT} applicationVersionId={undefined} />);
    await screen.findByTestId('evaluation-dimension-row-3');
    expect(styleOf(screen.getByTestId('evaluation-library-view')).gap).toBe(spacingStep(1));
    expectRule(screen.getByTestId('evaluation-panel').firstElementChild, `margin-bottom: ${spacingStep(1.5)};`);
  });

  it('has the scale around the sign of loading', async () => {
    renderWithEvaluationProviders(<EvaluationLibraryView projectId={PROJECT} applicationId={AGENT} />);
    expectRule((await screen.findByRole('progressbar')).parentElement, `padding: ${spacingStep(4)};`);
  });

  it('has the scale in a row, between its parts and between its tags', () => {
    renderWithEvaluationProviders(<DimensionRow dimension={dimension} canEdit canDelete onEdit={vi.fn()} onDelete={vi.fn()} />);
    const row = screen.getByTestId('evaluation-dimension-row-3');
    const tags = screen.getByTestId('evaluation-dimension-tag-scale-3').parentElement;
    expect(styleOf(row).gap).toBe(spacingStep(2));
    expectRule(row, `padding: ${spacingStep(1.5)} 0px;`);
    expect(styleOf(row.firstElementChild).columnGap).toBe(spacingStep(1.5));
    expect(styleOf(row.firstElementChild).rowGap).toBe(spacingStep(0.5));
    expect(styleOf(tags).gap).toBe(spacingStep(0.5));
  });

  it('has the scale between the fields of the editor', () => {
    renderWithEvaluationProviders(
      <DimensionEditorFields form={DEFAULT_DIMENSION_FORM} isEdit={false} canScopeToAgent canPromote storedTier={undefined} onFieldChange={vi.fn()} onToggleEngine={vi.fn()} />,
    );
    const engines = screen.getByTestId('dimension-engine-ai').closest('label')?.parentElement;
    const rows = Array.from(document.querySelectorAll('div')).filter((box) => styleOf(box).gap === spacingStep(2));
    expect(styleOf(engines).gap).toBe(spacingStep(3));
    expect(styleOf(engines?.parentElement).gap).toBe(spacingStep(1));
    // The column of fields, the ends of the scale and the target.
    expect(rows).toHaveLength(3);
  });
});

describe('the datasets', () => {
  it('has the scale around the sign of loading and between the datasets', async () => {
    renderWithEvaluationProviders(<EvaluationDatasetsView projectId={PROJECT} applicationId={AGENT} />);
    expectRule((await screen.findByRole('progressbar')).parentElement, `padding: ${spacingStep(4)};`);
    await screen.findByTestId('evaluation-dataset-row-5');
    expect(styleOf(screen.getByTestId('evaluation-datasets-view')).gap).toBe(spacingStep(1));
  });

  it('has the scale in a row and its name in the signal role under the pointer and in keyboard focus', async () => {
    renderWithEvaluationProviders(<EvaluationDatasetsView projectId={PROJECT} applicationId={AGENT} />);
    const row = await screen.findByTestId('evaluation-dataset-row-5');
    expect(styleOf(row).gap).toBe(spacingStep(1.5));
    expectRule(row, `padding-top: ${spacingStep(1)};`);
    expectRule(row, `padding-bottom: ${spacingStep(1)};`);
    expectRule(row, `padding-left: ${spacingStep(1.5)};`);
    expectRule(row, `padding-right: ${spacingStep(1.5)};`);
    expect(rulesOf(row)).toMatch(/:hover \.evaluation-dataset-name[^{]*:focus-visible \.evaluation-dataset-name \{ color: var\(--el-palette-role-signal\); \}/);
  });

  it('has the scale in an opened dataset and an excluded case in the muted role', async () => {
    renderWithEvaluationProviders(<EvaluationDatasetsView projectId={PROJECT} applicationId={AGENT} />);
    await userEvent.click(await screen.findByTestId('evaluation-dataset-row-5'));
    const excluded = await screen.findByTestId('dataset-case-input-text-12');
    const panel = screen.getByTestId('dataset-cases-panel');
    const title = screen.getByTestId('dataset-cases-active-count').parentElement;
    expect(styleOf(panel).gap).toBe(spacingStep(1));
    expectRule(panel, `padding: ${spacingStep(1.5)};`);
    expect(styleOf(screen.getByTestId('dataset-case-11')).gap).toBe(spacingStep(1));
    expect(styleOf(title).gap).toBe(spacingStep(1));
    expect(styleOf(title?.parentElement).gap).toBe(spacingStep(1));
    expect(styleOf(screen.getByTestId('dataset-case-add').parentElement).gap).toBe(spacingStep(1));
    expectRule(excluded, 'color: var(--el-palette-role-textMuted);');
  });

  it('has the scale in the release gate of a dataset', async () => {
    renderWithEvaluationProviders(<EvaluationDatasetsView projectId={PROJECT} applicationId={AGENT} />);
    await userEvent.click(await screen.findByTestId('evaluation-dataset-row-5'));
    const criterion = await screen.findByTestId('release-gate-criterion-0');
    const suite = screen.getByTestId('release-gate-suite');
    expect(styleOf(suite).gap).toBe(spacingStep(1));
    expectRule(suite, `padding: ${spacingStep(1.5)};`);
    expect(styleOf(screen.getByTestId('release-gate-toggle').closest('label')?.parentElement).gap).toBe(spacingStep(2));
    expect(styleOf(screen.getByTestId('release-gate-criteria')).gap).toBe(spacingStep(1));
    expect(styleOf(criterion).gap).toBe(spacingStep(1));
  });
});

describe('the runs', () => {
  it('has the scale between the parts of the view', async () => {
    renderWithEvaluationProviders(<EvaluationRunsView projectId={PROJECT} applicationId={AGENT} applicationVersionId={undefined} />);
    expect(styleOf((await screen.findByTestId('run-limits-toggle')).parentElement).gap).toBe(spacingStep(1));
  });

  it('has the scale in the form that starts a run', () => {
    renderWithEvaluationProviders(
      <RunStartForm projectId={PROJECT} runs={[]} datasets={[]} dimensions={[]} suites={[]} applicationId={AGENT} applicationVersionId={undefined} isStarting={false} error={undefined} onStart={vi.fn()} />,
    );
    const form = screen.getByTestId('run-start-form');
    expect(styleOf(form).gap).toBe(spacingStep(1));
    expectRule(form, `padding: ${spacingStep(1.5)};`);
  });

  it('has the scale between the controls of an agent run', () => {
    renderWithEvaluationProviders(<SuiteRuntimeControls form={{ ...EMPTY_SUITE_FORM, executionMode: 'runtime_plane' }} disabled={false} onChange={vi.fn()} />);
    expect(styleOf(screen.getByTestId('suite-execution')).gap).toBe(spacingStep(1));
  });
});

describe('a scorecard', () => {
  it('has the scale between its cards, in the consumption and in the efficiency', async () => {
    renderWithEvaluationProviders(<RunInsights projectId={PROJECT} scorecard={scorecard} dimensionNames={new Map([['3', 'Tone']])} />);
    const row = await screen.findByTestId('run-consumption-agent');
    const consumption = screen.getByTestId('run-consumption');
    expect(styleOf(consumption.parentElement).gap).toBe(spacingStep(1.5));
    expect(styleOf(consumption).gap).toBe(spacingStep(0.5));
    expectRule(consumption, `padding: ${spacingStep(1.5)};`);
    expect(styleOf(row).gap).toBe(spacingStep(3));
    expect(styleOf(screen.getByTestId('run-efficiency-p50').parentElement).gap).toBe(spacingStep(3));
  });

  it('has the scale in the trajectory, between its figures and in the row of a case', () => {
    renderWithEvaluationProviders(<RunInsights projectId={PROJECT} scorecard={scorecard} dimensionNames={new Map([['3', 'Tone']])} />);
    const card = screen.getByTestId('run-trajectory');
    expect(styleOf(card).gap).toBe(spacingStep(1));
    expectRule(card, `padding: ${spacingStep(1.5)};`);
    expect(styleOf(screen.getByTestId('run-trajectory-p50').parentElement).gap).toBe(spacingStep(3));
    expect(styleOf(screen.getByTestId('trajectory-case-11').querySelector('summary')).gap).toBe(spacingStep(2));
  });

  it('has a failed step, a limit that ended a case and a broken path rule in the danger role', () => {
    const results: EvalRunResult[] = [
      {
        ...missed,
        evidence: {
          ...missed.evidence,
          agent_step_limit: true,
          path_check: {
            lines: [
              { rule: 'required', expected: 'required: read_total', actual: 'called 1 time(s)', held: true, judged: true },
              { rule: 'forbidden', expected: 'forbidden: send_mail', actual: 'called 1 time(s)', held: false, judged: true },
            ],
          },
          trajectory: {
            steps: 1, model_calls: 0, tool_calls: 1, tool_errors: 1, retries: 0, tools: [], truncated: false,
            items: [{ seq: 1, kind: 'tool_call', name: 'read_total', duration_ms: 30, error: 'no such page' }],
          },
        },
      },
      { ...missed, id: '2', dataset_case_id: '12', evidence: { input: 'question 12', agent_step_limit: true } },
    ];
    renderWithEvaluationProviders(<RunInsights projectId={PROJECT} scorecard={{ ...scorecard, results, total: 2 }} dimensionNames={new Map([['3', 'Tone']])} />);
    const tracked = within(screen.getByTestId('trajectory-case-11'));
    const untracked = within(screen.getByTestId('trajectory-untracked-12'));
    expectRule(tracked.getByText('ended at the step limit'), DANGER);
    expectRule(untracked.getByText('ended at the step limit'), DANGER);
    expectRule(tracked.getByTestId('trajectory-path-broken-11'), DANGER);
    expectRule(tracked.getByTestId('trajectory-path-line-broken').firstElementChild, DANGER);
    expect(rulesOf(tracked.getByTestId('trajectory-path-line-held').firstElementChild as Element)).not.toContain(DANGER);
    expectRule(tracked.getByText(/no such page/), DANGER);
  });

  it('has the scale between the parts of a human score and between its fields', async () => {
    renderWithEvaluationProviders(<HumanScoreCell projectId={PROJECT} run={run} result={missed} />);
    const save = await screen.findByTestId('human-score-save-11-3');
    expect(styleOf(screen.getByTestId('human-score-11-3')).gap).toBe(spacingStep(0.5));
    expect(styleOf(save.parentElement).gap).toBe(spacingStep(1));
  });
});

describe('Enhance with AI', () => {
  it('has the scale between the parts of a step and between the buttons', async () => {
    server.use(http.post(`${CORE}/eval_run_enhance/prompt_lib/:projectId/:runId`, () => HttpResponse.json({ error: 'not now' }, { status: 503 })));
    renderWithEvaluationProviders(<EnhanceWithAi projectId={PROJECT} scorecard={scorecard} />);
    await userEvent.click(screen.getByTestId('run-enhance'));
    const dialog = within(await screen.findByRole('dialog'));
    expect(styleOf((await dialog.findByTestId('enhance-error')).parentElement).gap).toBe(spacingStep(1.5));
    expect(styleOf(dialog.getByTestId('enhance-close').parentElement).gap).toBe(spacingStep(1));
  });

  it('has the scale in a proposed change', () => {
    renderWithEvaluationProviders(
      <CaseStep
        changes={[{ case_id: '11', dataset_id: '5', input: 'question 11', current_expected_output: 'old', expected_output: 'new', rationale: 'Too narrow.' }]}
        accepted={new Set()}
        onToggle={vi.fn()}
      />,
    );
    const change = screen.getByTestId('enhance-case-11');
    expect(styleOf(change).gap).toBe(spacingStep(0.5));
    expectRule(change, `padding: ${spacingStep(1)} 0px;`);
  });

  it('has the scale between the lines of the review', () => {
    renderWithEvaluationProviders(
      <EnhanceReview counts={{ instructions: 1, dimensions: 0, cases: 0 }} applied={undefined} applying={false} error={undefined} onRequestPublish={undefined} />,
    );
    expect(styleOf(screen.getByTestId('enhance-review')).gap).toBe(spacingStep(1));
  });

  it('has a change that was not saved in the danger role, a saved one not', () => {
    renderWithEvaluationProviders(
      <EnhanceReview
        counts={{ instructions: 1, dimensions: 1, cases: 0 }}
        applied={[{ kind: 'dimension', id: '3', label: 'Tone', error: new Error('not now') }, { kind: 'instructions', id: 'instructions', label: '' }]}
        applying={false}
        error={undefined}
        onRequestPublish={undefined}
      />,
    );
    expectRule(screen.getByRole('alert'), DANGER);
    expect(rulesOf(screen.getByTestId('enhance-applied-instructions-instructions').firstElementChild as Element)).not.toContain(DANGER);
  });
});
