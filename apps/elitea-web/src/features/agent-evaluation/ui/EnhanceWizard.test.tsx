import { StrictMode, type ReactNode } from 'react';

import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { EvalRunResult, EvalScorecard } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { RequestPublishSlot, type RequestPublishArgs } from '../model/requestPublishSlot';
import { EnhanceWithAi } from './EnhanceWizard';

const BASE = '/api/v2';
const LIFECYCLE = `${BASE}/elitea_core`;

const proposal = {
  run_id: '9',
  application_id: '00000042-0000-4000-8001-000000000000',
  application_version_id: '00000007-0000-4000-8001-000000000000',
  summary: 'The agent answers vaguely.',
  analysed_rows: 2,
  missed_rows: 2,
  instruction_patch: { rationale: 'Be concrete.', instructions: 'be helpful\nand concrete' },
  dimension_changes: [
    {
      dimension_id: '3',
      dimension_name: 'Helpfulness',
      description: 'Does it give a concrete answer?',
      default_target: 3,
      default_target_operator: '>=',
      rationale: 'Rubric was loose.',
    },
  ],
  dataset_changes: [
    {
      case_id: '11',
      dataset_id: '5',
      input: 'what is Go?',
      current_expected_output: 'old',
      expected_output: 'Go is a compiled language',
      rationale: 'Too narrow.',
    },
  ],
};

/** Two of three cases missed: case 11 on both dimensions, case 12 on one. Case 13 met both. */
const scorecard = {
  run: {
    id: '9',
    dataset_id: '5',
    application_id: '00000042-0000-4000-8001-000000000000',
    status: 'finished',
    execution_mode: 'predict_blocking',
    progress: { done: 3, total: 3 },
    headline_score: 40,
    snapshot: {
      dimensions: { '3': { name: 'Helpfulness' }, '4': { name: 'English' } },
      bindings: [
        { dimension_id: '3', engine: 'ai', target: 4, target_operator: '>=' },
        { dimension_id: '4', engine: 'ai', target: 1, target_operator: '>=' },
      ],
    },
  },
  results: [
    result('r1', '11', '3', { native_score: 2, normalized_score: 25, target_met: false }),
    result('r2', '11', '4', { native_score: 0, normalized_score: 0, target_met: false }),
    result('r3', '12', '3', { native_score: 5, normalized_score: 100, target_met: true }),
    result('r4', '12', '4', { native_score: 0, normalized_score: 0, target_met: false }),
    result('r5', '13', '3', { native_score: 5, normalized_score: 100, target_met: true }),
    result('r6', '13', '4', { native_score: 1, normalized_score: 100, target_met: true }),
  ],
  headline_score: 40,
  total: 6,
  offset: 0,
  unavailable: [],
} satisfies EvalScorecard;

function result(
  id: string,
  caseId: string,
  dimensionId: string,
  score: Pick<EvalRunResult, 'native_score' | 'normalized_score' | 'target_met'>,
): EvalRunResult {
  return {
    id,
    run_id: '9',
    dataset_case_id: caseId,
    dimension_id: dimensionId,
    status: 'ok',
    evidence: { input: `question of case ${caseId}` },
    ...score,
  };
}

interface Recorded {
  versions: Record<string, unknown>[];
  /** Bodies of the in-place updates of the pinned version. */
  updates: Record<string, unknown>[];
  dimensions: Record<string, unknown>[];
  cases: Record<string, unknown>[];
  publishCalls: string[];
  enhanceCalls: number;
}

function mockServer(
  options: {
    readonly versionStatus?: number;
    readonly proposal?: Record<string, unknown>;
    readonly failFirstVersion?: boolean;
    /** The status of the pinned version; `draft` when absent. */
    readonly baseStatus?: string;
  } = {},
): Recorded {
  const recorded: Recorded = { versions: [], updates: [], dimensions: [], cases: [], publishCalls: [], enhanceCalls: 0 };
  server.use(
    http.post(`${LIFECYCLE}/eval_run_enhance/prompt_lib/:projectId/:runId`, () => {
      recorded.enhanceCalls += 1;
      return HttpResponse.json(options.proposal ?? proposal);
    }),
    http.get(`${LIFECYCLE}/version/prompt_lib/:projectId/:applicationId/:versionId`, () =>
      HttpResponse.json({
        id: '00000007-0000-4000-8001-000000000000',
        application_id: '00000042-0000-4000-8001-000000000000',
        name: 'base',
        status: options.baseStatus ?? 'draft',
        instructions: 'be helpful',
        agent_type: 'openai',
        llm_settings: { model_name: 'qwen' },
      }),
    ),
    http.get(`${LIFECYCLE}/agent_registry/prompt_lib/:projectId/:applicationId`, () =>
      HttpResponse.json({ risk_tier: 'medium' }),
    ),
    http.get(`${LIFECYCLE}/eval_dimensions/prompt_lib/:projectId`, () =>
      HttpResponse.json({
        rows: [
          {
            id: '3',
            name: 'Helpfulness',
            description: 'old rubric',
            tier: 'project',
            application_id: null,
            allowed_engines: ['ai'],
            scale_type: 'ordinal',
            scale_min: 1,
            scale_max: 5,
            polarity: 'higher_better',
            default_weight: 2,
            default_target: 4,
            default_target_operator: '>=',
            code: '',
            return_contract: '',
          },
        ],
        total: 1,
      }),
    ),
    http.get(`${LIFECYCLE}/eval_dataset/prompt_lib/:projectId/:datasetId`, () =>
      HttpResponse.json({
        id: '5',
        name: 'ds',
        cases: [
          {
            id: '11',
            dataset_id: '5',
            input: 'what is {{x}}?',
            variables: { x: 'Go' },
            expected_output: 'old',
            excluded: false,
          },
        ],
      }),
    ),
    http.post(`${LIFECYCLE}/versions/prompt_lib/:projectId/:applicationId`, async ({ request }) => {
      recorded.versions.push((await request.json()) as Record<string, unknown>);
      if (options.failFirstVersion === true && recorded.versions.length === 1)
        return HttpResponse.json({ error: 'try again later' }, { status: 503 });
      if (options.versionStatus !== undefined)
        return HttpResponse.json({ error: 'version create is not permitted' }, { status: options.versionStatus });
      return HttpResponse.json({ id: '00000008-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'eval-fix-9', status: 'draft' }, { status: 201 });
    }),
    http.put(`${LIFECYCLE}/version/prompt_lib/:projectId/:applicationId/:versionId`, async ({ request }) => {
      recorded.updates.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ id: '00000007-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', name: 'base', status: 'draft' }, { status: 201 });
    }),
    http.put(`${LIFECYCLE}/eval_dimension/prompt_lib/:projectId/:dimensionId`, async ({ request }) => {
      recorded.dimensions.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ id: '3' });
    }),
    http.put(`${LIFECYCLE}/eval_dataset_case/prompt_lib/:projectId/:datasetId/:caseId`, async ({ request }) => {
      recorded.cases.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ id: '11' });
    }),
    // Publishing is the agent's release path. The wizard must never call it.
    http.post(`${LIFECYCLE}/publish/*`, () => {
      recorded.publishCalls.push('publish');
      return HttpResponse.json({}, { status: 500 });
    }),
  );
  return recorded;
}

async function openWizard(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.click(await screen.findByTestId('run-enhance'));
}

async function toReview(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  for (let step = 0; step < 4; step += 1) {
    await user.click(await screen.findByTestId('enhance-next'));
  }
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('EnhanceWizard', () => {
  it('walks the three proposals and saves each accepted fix through its own route', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);

    expect(await screen.findByTestId('enhance-summary')).toHaveTextContent('The agent answers vaguely.');
    await user.click(screen.getByTestId('enhance-next'));
    // Step 2: the patch is shown against the PINNED version's instructions.
    expect(await screen.findByTestId('enhance-instruction-diff')).toHaveTextContent('and concrete');
    await user.click(screen.getByTestId('enhance-next'));
    expect(screen.getByTestId('enhance-dimension-3')).toHaveTextContent('New target: >= 3');
    await user.click(screen.getByTestId('enhance-next'));
    expect(screen.getByTestId('enhance-case-11')).toHaveTextContent('Too narrow.');
    await user.click(screen.getByTestId('enhance-next'));
    expect(screen.getByTestId('enhance-review-summary')).toHaveTextContent(
      '1 instruction draft, 1 dimension change(s), 1 expected-output change(s)',
    );

    await user.click(screen.getByTestId('enhance-save'));
    expect(await screen.findByTestId('enhance-draft-created')).toHaveTextContent('It is not published.');

    // A NEW VERSION built from the pinned one, as a draft with copied skills.
    expect(recorded.versions).toHaveLength(1);
    expect(recorded.versions[0]).toMatchObject({
      instructions: 'be helpful\nand concrete',
      agent_type: 'openai',
      llm_settings: { model_name: 'qwen' },
      copy_skills_from_version_id: '00000007-0000-4000-8001-000000000000',
      copy_tools_from_version_id: '00000007-0000-4000-8001-000000000000',
    });
    expect(recorded.versions[0]?.['name']).toMatch(/^eval-fix-9-[a-z0-9]+$/);
    // The dimension keeps its stored weight and scale; only rubric and target move.
    expect(recorded.dimensions[0]).toMatchObject({
      description: 'Does it give a concrete answer?',
      default_target: 3,
      default_target_operator: '>=',
      default_weight: 2,
      scale_max: 5,
    });
    // The case keeps its stored input and variables.
    expect(recorded.cases[0]).toEqual({
      input: 'what is {{x}}?',
      variables: { x: 'Go' },
      expected_output: 'Go is a compiled language',
    });
    // Nothing was published.
    expect(recorded.publishCalls).toEqual([]);
  });

  it('saves only what is still ticked', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);

    await screen.findByTestId('enhance-summary');
    await user.click(screen.getByTestId('enhance-next'));
    await user.click(await screen.findByRole('checkbox', { name: /Use these instructions/ }));
    await user.click(screen.getByTestId('enhance-next'));
    await user.click(screen.getByTestId('enhance-next'));
    await user.click(screen.getByTestId('enhance-next'));
    await user.click(screen.getByTestId('enhance-save'));

    await waitFor(() => expect(recorded.cases).toHaveLength(1));
    expect(recorded.versions).toHaveLength(0);
    expect(recorded.dimensions).toHaveLength(1);
  });

  // A refused version write must not hide that the other fixes were saved.
  it('reports a refused instruction patch and still saves the others', async () => {
    const recorded = mockServer({ versionStatus: 403 });
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await toReview(user);
    await user.click(screen.getByTestId('enhance-save'));

    expect(await screen.findByTestId('enhance-applied-instructions-instructions')).toHaveTextContent(
      'was not saved: version create is not permitted',
    );
    expect(screen.getByTestId('enhance-applied-dimension-3')).toHaveTextContent('saved');
    expect(recorded.dimensions).toHaveLength(1);
    expect(recorded.cases).toHaveLength(1);
    expect(screen.queryByTestId('enhance-request-publish')).toBeNull();
  });

  it('sends the new draft to the change request dialog the page supplies, not to publish', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    const asked: RequestPublishArgs[] = [];
    const renderRequestPublish = (args: RequestPublishArgs): ReactNode => {
      asked.push(args);
      return <div data-testid="request-publish-dialog">{args.versionId}</div>;
    };
    renderWithEvaluationProviders(
      <RequestPublishSlot.Provider value={renderRequestPublish}>
        <EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />
      </RequestPublishSlot.Provider>,
    );
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await toReview(user);
    await user.click(screen.getByTestId('enhance-save'));
    await user.click(await screen.findByTestId('enhance-request-publish'));

    const dialog = await screen.findByTestId('request-publish-dialog');
    expect(dialog.textContent).toBe('00000008-0000-4000-8001-000000000000');
    expect(asked.at(-1)?.versionId).toBe('00000008-0000-4000-8001-000000000000');
    expect(recorded.publishCalls).toEqual([]);
  });

  it('offers no publish step when the page supplies no change request dialog', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await toReview(user);
    await user.click(screen.getByTestId('enhance-save'));

    expect(await screen.findByTestId('enhance-draft-created')).toBeInTheDocument();
    expect(screen.queryByTestId('enhance-request-publish')).toBeNull();
    expect(recorded.publishCalls).toEqual([]);
  });

  it('names why the model could not propose', async () => {
    server.use(
      http.post(`${LIFECYCLE}/eval_run_enhance/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json(
          { error: 'no scored case missed its target, so there is nothing to enhance' },
          { status: 422 },
        ),
      ),
    );
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    expect(await screen.findByTestId('enhance-error')).toHaveTextContent('nothing to enhance');
    expect(screen.getByTestId('enhance-next')).toBeDisabled();
  });

  // Save is a retry of exactly the failures: it never makes a second draft.
  it('retries only the fixes that failed', async () => {
    const recorded = mockServer({ failFirstVersion: true });
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await toReview(user);
    await user.click(screen.getByTestId('enhance-save'));
    expect(await screen.findByTestId('enhance-applied-instructions-instructions')).toHaveTextContent('was not saved');
    expect(recorded.dimensions).toHaveLength(1);

    // Save is still available: only the instruction patch is left to save.
    await waitFor(() => expect(screen.getByTestId('enhance-save')).toBeEnabled());
    expect(screen.getByTestId('enhance-review-summary')).toHaveTextContent(
      '1 instruction draft, 0 dimension change(s), 0 expected-output change(s)',
    );
    await user.click(screen.getByTestId('enhance-save'));
    expect(await screen.findByTestId('enhance-draft-created')).toBeInTheDocument();
    expect(recorded.versions).toHaveLength(2);
    expect(recorded.dimensions).toHaveLength(1);
    expect(recorded.cases).toHaveLength(1);
    // Two attempts, two distinct names: the retry cannot collide with the first.
    await waitFor(() => expect(screen.getByTestId('enhance-save')).toBeDisabled());
  });

  // Each ask is a billed model call: StrictMode must not double it.
  it('asks the model once per click, also under StrictMode', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(
      <StrictMode>
        <EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />
      </StrictMode>,
    );
    expect(recorded.enhanceCalls).toBe(0);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    expect(recorded.enhanceCalls).toBe(1);
  });

  it('says why no instruction patch was requested', async () => {
    mockServer({
      proposal: {
        ...proposal,
        instruction_patch: null,
        instruction_patch_unavailable: 'the instructions are longer than 24000 characters',
      },
    });
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await user.click(screen.getByTestId('enhance-next'));
    expect(await screen.findByTestId('enhance-nothing')).toHaveTextContent('longer than 24000 characters');
  });

  it('states which target the run was judged against and that the default changes', async () => {
    mockServer({
      proposal: {
        ...proposal,
        dimension_changes: [{ ...proposal.dimension_changes[0], run_target: 4, run_target_operator: '>=' }],
      },
    });
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await user.click(screen.getByTestId('enhance-next'));
    await user.click(screen.getByTestId('enhance-next'));
    expect(screen.getByTestId('enhance-run-target-3')).toHaveTextContent('judged against >= 4');
    expect(screen.getByTestId('enhance-run-target-3')).toHaveTextContent('default target');
  });

  // Issue 4161: name the new version, or update an unreleased draft in place.
  async function toInstructions(user: ReturnType<typeof userEvent.setup>): Promise<void> {
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await user.click(screen.getByTestId('enhance-next'));
    await screen.findByTestId('enhance-version-choice');
  }

  it('saves the new version under the name the person typed', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await toInstructions(user);

    await user.type(screen.getByTestId('enhance-version-name'), '  Concise answers  ');
    for (let step = 0; step < 3; step += 1) await user.click(await screen.findByTestId('enhance-next'));
    await user.click(await screen.findByTestId('enhance-save'));
    await screen.findByTestId('enhance-draft-created');

    expect(recorded.versions).toHaveLength(1);
    expect(recorded.versions[0]?.['name']).toBe('Concise answers');
    expect(recorded.updates).toEqual([]);
  });

  it('updates the pinned version in place when it is an unreleased draft, and creates no version', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await toInstructions(user);

    expect(screen.getByTestId('enhance-in-place-note')).toHaveTextContent('Rewrites this version');
    await user.click(screen.getByTestId('enhance-in-place'));
    expect(screen.getByTestId('enhance-version-name')).toBeDisabled();
    for (let step = 0; step < 3; step += 1) await user.click(await screen.findByTestId('enhance-next'));
    await user.click(await screen.findByTestId('enhance-save'));
    await waitFor(() => expect(recorded.updates).toHaveLength(1));

    expect(recorded.updates[0]).toMatchObject({ name: 'base', instructions: 'be helpful\nand concrete' });
    // The result says what happened: nothing was created.
    expect(await screen.findByTestId('enhance-draft-created')).toHaveTextContent('updated in place');
    expect(recorded.versions).toEqual([]);
    expect(recorded.publishCalls).toEqual([]);
  });

  it('does not offer in place for a version that is not an unreleased draft, and says why', async () => {
    const recorded = mockServer({ baseStatus: 'published' });
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await toInstructions(user);

    expect(screen.getByRole('checkbox', { name: /in place/i })).toBeDisabled();
    expect(screen.getByTestId('enhance-in-place-note')).toHaveTextContent('base is not an unreleased draft (it is published)');
    expect(recorded.updates).toEqual([]);
  });

  // Issue 4158: the wizard starts with what the run missed.
  it('starts at Analysis with the coverage figures and every missed result', async () => {
    mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');

    expect(screen.getByTestId('enhance-figure-cases')).toHaveTextContent('3 of 3');
    // Helpfulness averages 4 against >= 4 (met); English averages 0.33 against >= 1 (missed).
    expect(screen.getByTestId('enhance-figure-targets')).toHaveTextContent('1 of 2');
    expect(screen.getByTestId('enhance-figure-dimensions')).toHaveTextContent('2');
    expect(screen.getByTestId('enhance-figure-below')).toHaveTextContent('2');
    // The figures name what is behind them (issue 4158): the cases and the dimensions.
    expect(screen.getByTestId('enhance-figure-below-detail')).toHaveTextContent(/^Cases \d+, \d+$/);
    expect(screen.getByTestId('enhance-figure-dimensions-detail')).toHaveTextContent('Helpfulness');
    expect(screen.getByTestId('enhance-figure-dimensions-detail')).toHaveTextContent('English');
    expect(screen.getAllByTestId(/^enhance-missed-r\d$/)).toHaveLength(3);
    expect(screen.getByTestId('enhance-missed-r1')).toHaveTextContent('Case 11');
    expect(screen.getByTestId('enhance-missed-r1')).toHaveTextContent('Helpfulness');
    expect(screen.getByTestId('enhance-missed-r1')).toHaveTextContent('25 / 100');
    expect(screen.getByTestId('enhance-missed-r1')).toHaveTextContent('question of case 11');
    expect(screen.queryByTestId('enhance-back')).toBeNull();
    // The diagnosis is the model's, and the page says the cases are not.
    expect(screen.getByTestId('enhance-analysis')).toHaveTextContent('Diagnosis by the model');
    expect(screen.getByTestId('enhance-analysis')).toHaveTextContent('not from the model');
  });

  it('names the cases behind a dimension change from the results', async () => {
    mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await user.click(screen.getByTestId('enhance-next'));
    await user.click(screen.getByTestId('enhance-next'));
    expect(screen.getByTestId('enhance-dimension-cases-3')).toHaveTextContent(/target: 11$/);
  });

  it('claims no cases for a dimension that no result missed', async () => {
    mockServer();
    const user = userEvent.setup();
    const onlyEnglish = { ...scorecard, results: scorecard.results.filter((entry) => entry.dimension_id === '4') };
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={onlyEnglish} />);
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await user.click(screen.getByTestId('enhance-next'));
    await user.click(screen.getByTestId('enhance-next'));
    expect(screen.getByTestId('enhance-dimension-3')).toBeInTheDocument();
    expect(screen.queryByTestId('enhance-dimension-cases-3')).toBeNull();
  });

  // The figures are the run's own: a model that fails does not take them away.
  it('keeps the figures and the cases when the model fails', async () => {
    server.use(
      http.post(`${LIFECYCLE}/eval_run_enhance/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json({ error: 'the model did not answer' }, { status: 502 }),
      ),
    );
    const user = userEvent.setup();
    renderWithEvaluationProviders(<EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />);
    await openWizard(user);
    expect(await screen.findByTestId('enhance-error')).toBeInTheDocument();
    expect(screen.getByTestId('enhance-figure-below')).toHaveTextContent('2');
    expect(screen.queryByTestId('enhance-summary')).toBeNull();
  });

  // The proposal is billed, so looking at a result must not throw it away.
  it('opens a result on the scorecard and comes back to the same proposal', async () => {
    const recorded = mockServer();
    const user = userEvent.setup();
    renderWithEvaluationProviders(
      <>
        <div id="scorecard-result-r4" tabIndex={-1} data-testid="row" />
        <EnhanceWithAi projectId={'00000001-0000-4000-8001-000000000000'} scorecard={scorecard} />
      </>,
    );
    await openWizard(user);
    await screen.findByTestId('enhance-summary');
    await user.click(screen.getByTestId('enhance-missed-open-r4'));

    await waitFor(() => expect(screen.getByTestId('row')).toHaveFocus());
    await waitFor(() => expect(screen.queryByTestId('enhance-analysis')).toBeNull());
    await user.click(screen.getByTestId('run-enhance-resume'));
    expect(await screen.findByTestId('enhance-summary')).toHaveTextContent('The agent answers vaguely.');
    expect(recorded.enhanceCalls).toBe(1);
  });
});
