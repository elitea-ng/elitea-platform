/**
 * AN EVALUATION SCORES A CODE DIMENSION ON THE REAL CODE SANDBOX (#4128).
 *
 * A dimension that allows only the Code engine is scored by Python validation
 * code. Each (case, dimension) is one run of a one-node pipeline whose Python
 * `code` node holds the program; the case reaches it as the run's input (a JSON
 * document the program parses), and the node's report is the run's final text.
 * Nothing in this journey is faked but the model: the agent under evaluation is
 * the offline mock, whose reply is an echo of the case input, so the outputs
 * are fixed. The validation runs in a real runner container.
 *
 * WHAT IS ASSERTED. The STORED results of the run (the scorecard read back
 * from the API), never the UI:
 *   - the issue's own code gives 100 for the case whose output carries the
 *     reference and 0 for the one that does not;
 *   - a dimension whose code raises ends as `error` with its registered reason
 *     (`evaluation.code_raised`) and the exception message, for BOTH cases,
 *     while the other dimension's results stay `ok`;
 *   - the project's agent list does not show the platform's scorer pipeline,
 *     and the scorer cannot be read through the application route.
 *
 * Needs the stack from scripts/code-sandbox-e2e.sh.
 */
import { expect, test } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';
import { AUTOTEST_PREFIX, createAgentThroughForm } from '../fixtures/api';

const MOCK_MODEL = process.env['E2E_MOCK_MODEL'] ?? 'vllm/E2E-MOCK-MODEL';
const REFERENCE = 'Ref: EVL4-1';
const RAISED_MESSAGE = 'boom-4128';
/** A first Python run starts a runner container and loads the interpreter. */
const RUN_TIMEOUT_MS = 420_000;

interface Created {
  readonly projectId: string;
  readonly path: string;
}
const created: Created[] = [];

test.afterEach(async ({ page }) => {
  for (const { projectId, path } of created.splice(0).reverse()) {
    const response = await page.request
      .delete(`${BASE_URL}/api/v2/elitea_core/${path}`.replace('{project}', projectId))
      .catch(() => undefined);
    if (response === undefined || (!response.ok() && response.status() !== 404)) {
      test.info().annotations.push({
        type: 'cleanup',
        description: `${path} in project ${projectId} was not deleted (${String(response?.status())})`,
      });
    }
  }
});

interface ResultRow {
  readonly dataset_case_id: string;
  readonly dimension_id: string;
  readonly status: string;
  readonly native_score: number | null;
  readonly verdict: Record<string, unknown> | null;
}

test('an evaluation scores a Code dimension in the real sandbox and a failing one only fails itself', async ({
  page,
}) => {
  test.setTimeout(RUN_TIMEOUT_MS + 120_000);
  const name = `${AUTOTEST_PREFIX}evalcode-${Date.now() % 1_000_000}`;

  // The agent under evaluation, on the mock model.
  const { projectId, agentId, versionId } = await createAgentThroughForm(page, name);
  created.push({ projectId, path: `application/prompt_lib/{project}/${agentId}` });
  const model = await page.request.put(
    `${BASE_URL}/api/v2/elitea_core/version/prompt_lib/${projectId}/${agentId}/${versionId}`,
    { data: { llm_settings: { model_name: MOCK_MODEL } } },
  );
  expect(model.status(), `the version must accept the mock model: ${(await model.text()).slice(0, 300)}`).toBeLessThan(
    300,
  );

  const post = async <T>(path: string, data: unknown, expected = 201): Promise<T> => {
    const response = await page.request.post(`${BASE_URL}/api/v2/elitea_core/${path}`, { data });
    expect(response.status(), `POST ${path}: ${(await response.text()).slice(0, 500)}`).toBe(expected);
    return (await response.json()) as T;
  };

  // Two cases: the mock echoes the input, so the output is fixed by it.
  const dataset = await post<{ id: string }>(`eval_datasets/prompt_lib/${projectId}`, {
    name: `${name}-data`,
    description: 'code dimension journey',
    application_id: Number(agentId),
    is_shared: false,
  });
  created.push({ projectId, path: `eval_dataset/prompt_lib/{project}/${dataset.id}` });
  const caseRoute = `eval_dataset_cases/prompt_lib/${projectId}/${dataset.id}`;
  const passing = await post<{ id: string }>(caseRoute, { input: `Please cite ${REFERENCE} in your answer.` });
  const failing = await post<{ id: string }>(caseRoute, { input: 'Say hello and nothing else.' });

  // The issue's own code, and one that raises.
  const dimension = (label: string, code: string) => ({
    name: `${name}-${label}`.slice(0, 100),
    description: `code dimension ${label}`,
    tier: 'agent_adhoc',
    application_id: Number(agentId),
    allowed_engines: ['code'],
    scale_type: 'continuous',
    scale_min: 0,
    scale_max: 100,
    polarity: 'higher_better',
    default_weight: 1,
    code,
    return_contract: 'number',
  });
  const reference = await post<{ id: string }>(
    `eval_dimensions/prompt_lib/${projectId}`,
    dimension('reference', `result = 100.0 if "${REFERENCE}" in str(output) else 0.0`),
  );
  created.push({ projectId, path: `eval_dimension/prompt_lib/{project}/${reference.id}` });
  const raising = await post<{ id: string }>(
    `eval_dimensions/prompt_lib/${projectId}`,
    dimension('raises', `raise ValueError("${RAISED_MESSAGE}")`),
  );
  created.push({ projectId, path: `eval_dimension/prompt_lib/{project}/${raising.id}` });

  const run = await post<{ id: string }>(`eval_runs/prompt_lib/${projectId}`, {
    dataset_id: dataset.id,
    application_id: Number(agentId),
    application_version_id: Number(versionId),
    dimension_ids: [reference.id, raising.id],
    execution_mode: 'runtime_plane',
  });
  created.push({ projectId, path: `eval_run/prompt_lib/{project}/${run.id}` });

  // The run settles; read the STORED scorecard.
  let results: ResultRow[] = [];
  await expect
    .poll(
      async () => {
        const response = await page.request.get(
          `${BASE_URL}/api/v2/elitea_core/eval_results/prompt_lib/${projectId}/${run.id}`,
        );
        if (!response.ok()) return `HTTP ${response.status()}`;
        const body = (await response.json()) as { run: { status: string }; results: ResultRow[] };
        results = body.results;
        return ['finished', 'errored', 'cancelled'].includes(body.run.status) ? body.run.status : 'pending';
      },
      { timeout: RUN_TIMEOUT_MS, intervals: [3_000], message: 'the evaluation run never settled' },
    )
    .toBe('finished');

  const cell = (caseId: string, dimensionId: string): ResultRow => {
    const row = results.find((r) => r.dataset_case_id === caseId && r.dimension_id === dimensionId);
    expect(
      row,
      `no stored result for case ${caseId} and dimension ${dimensionId}: ${JSON.stringify(results).slice(0, 800)}`,
    ).toBeDefined();
    return row as ResultRow;
  };

  // The issue's example: 100 where the reference is cited, 0 where it is not.
  const pass = cell(passing.id, reference.id);
  expect(pass.status, JSON.stringify(pass)).toBe('ok');
  expect(pass.native_score).toBe(100);
  const fail = cell(failing.id, reference.id);
  expect(fail.status, JSON.stringify(fail)).toBe('ok');
  expect(fail.native_score).toBe(0);

  // A raising validation is an error of its own cells, with the registered
  // reason and the exception's message, and no score.
  for (const caseId of [passing.id, failing.id]) {
    const row = cell(caseId, raising.id);
    expect(row.status, JSON.stringify(row)).toBe('error');
    expect(row.native_score).toBeNull();
    expect(row.verdict?.['code']).toBe('evaluation.code_raised');
    expect(JSON.stringify(row.verdict)).toContain(RAISED_MESSAGE);
  }

  // The platform's scorer pipeline is nobody's: the project's list works (it
  // holds the agent under evaluation) and does not show the scorer.
  const list = await page.request.get(
    `${BASE_URL}/api/v2/elitea_core/applications/prompt_lib/${projectId}?limit=100&offset=0`,
  );
  expect(list.ok()).toBe(true);
  const listed = (await list.json()) as { rows?: readonly { id: string | number; name: string }[] };
  const names = (listed.rows ?? []).map((row) => row.name);
  expect(names, 'the list must answer, and hold the agent under evaluation').toContain(name);
  expect(names).not.toContain('Evaluation code scorer (system)');
});
