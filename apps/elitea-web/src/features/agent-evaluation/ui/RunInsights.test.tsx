import { screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import type { EvalRun, EvalScorecard } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { formatCost } from '../lib/insightsFormat';
import { RunInsights } from './RunInsights';

const BASE = '/api/v2';

function figures(tokens: number, cost: number) {
  return { llm_calls: 2, prompt_tokens: tokens / 2, completion_tokens: tokens / 2, total_tokens: tokens, errors: 0, avg_duration_ms: 10, unpriced_calls: 0, total_cost: cost };
}

function analytics(overrides: Record<string, unknown> = {}) {
  return {
    run_id: '00000009-0000-4000-8001-000000000000', application_id: '00000042-0000-4000-8001-000000000000', application_version_id: '00000009-0000-4000-8001-000000000000', status: 'finished', created_by: '00000001-0000-4000-8001-000000000000',
    created_at: '2026-11-02T00:00:00Z', available: true,
    totals: figures(1000, 0.5), agent: figures(800, 0.4), judge: figures(200, 0.1),
    ...overrides,
  };
}

function run(id: string, overrides: Partial<EvalRun> = {}): EvalRun {
  return {
    id, dataset_id: '5', application_id: '00000042-0000-4000-8001-000000000000', status: 'finished', execution_mode: 'predict_blocking',
    progress: { done: 2, total: 2 }, headline_score: 75, created_at: `2026-11-0${id}T00:00:00Z`, ...overrides,
  };
}

function row(runId: string, caseId: string, normalized: number, latency?: number, timedOut = false) {
  return {
    id: `${runId}-${caseId}`, run_id: runId, dataset_case_id: caseId, dimension_id: '3', status: 'ok',
    native_score: 4, normalized_score: normalized,
    evidence: latency === undefined ? {} : { agent_latency_ms: latency, ...(timedOut ? { agent_timed_out: true } : {}) },
  };
}

function scorecard(current: EvalRun, results: unknown[]): EvalScorecard {
  return { run: current, results, headline_score: current.headline_score, total: results.length, offset: 0, unavailable: [] } as unknown as EvalScorecard;
}

const previousQueries: URLSearchParams[] = [];

function mockHistory(options: { readonly previous?: boolean } = {}): void {
  previousQueries.length = 0;
  server.use(
    // The previous run is a server-side query: nearest older scored run, one row.
    http.get(`${BASE}/elitea_core/eval_runs/prompt_lib/:projectId`, ({ request }) => {
      previousQueries.push(new URL(request.url).searchParams);
      const rows = options.previous === false ? [] : [run('00000001-0000-4000-8001-000000000000', { headline_score: 50 })];
      return HttpResponse.json({ rows, total: rows.length });
    }),
    http.get(`${BASE}/elitea_core/eval_results/prompt_lib/:projectId/:runId`, ({ params }) =>
      HttpResponse.json(scorecard(run(String(params['runId']), { headline_score: 50 }), [row('00000001-0000-4000-8001-000000000000', 'a', 40, 2000), row('00000001-0000-4000-8001-000000000000', 'b', 60, 3000)])),
    ),
  );
}

const names = new Map([['3', 'Helpfulness']]);

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('RunInsights', () => {
  it('shows agent and judge consumption apart, and the efficiency strip from recorded latency', async () => {
    server.use(http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json(analytics())));
    mockHistory();
    const current = run('2');
    renderWithEvaluationProviders(
      <RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(current, [row('2', 'a', 80, 1000), row('2', 'b', 70, 5000, true)])} />,
    );

    expect(await screen.findByTestId('run-consumption-agent')).toHaveTextContent('800 tokens');
    expect(screen.getByTestId('run-consumption-judge')).toHaveTextContent('200 tokens');
    expect(screen.getByTestId('run-efficiency-p50')).toHaveTextContent('1.0 s');
    expect(screen.getByTestId('run-efficiency-p95')).toHaveTextContent('5.0 s');
    expect(screen.getByTestId('run-efficiency-timeouts')).toHaveTextContent('1');
    expect(screen.getByTestId('run-efficiency-tokens')).toHaveTextContent('500');
  });

  it('compares with the previous run on the same dataset', async () => {
    server.use(http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json(analytics())));
    mockHistory();
    renderWithEvaluationProviders(
      <RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), [row('2', 'a', 80, 1000), row('2', 'b', 70, 1000)])} />,
    );

    // 75 against 50, and the dimension average moved from 50 to 75.
    await waitFor(() => expect(screen.getByTestId('run-comparison-headline')).toHaveTextContent('+25.0'));
    expect(screen.getByTestId('run-comparison-dimension-3')).toHaveTextContent('Helpfulness: +25.0');
    // 1.0 s against a reference p50 of 2.0 s is a 1 s drop: inside the 2 s noise band.
    expect(screen.getByTestId('run-comparison-verdict-p50')).toHaveTextContent('Within noise');
    expect(screen.getByTestId('run-comparison-cases')).toHaveTextContent('Compared on 2 of 2 cases');
    expect(screen.getByTestId('run-comparison-rule')).toHaveTextContent('Latency and final-answer changes within ±15% or 2 s count as noise');
    expect(screen.queryByTestId('run-comparison-slower')).toBeNull();
    expect(previousQueries[0]?.get('before_run_id')).toBe('2');
    expect(previousQueries[0]?.get('scored_only')).toBe('true');
    expect(previousQueries[0]?.get('limit')).toBe('200');
    expect(previousQueries[0]?.get('dataset_id')).toBe('5');
  });

  it('says there is no earlier run instead of comparing with nothing', async () => {
    server.use(http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json(analytics())));
    mockHistory({ previous: false });
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), [row('2', 'a', 80, 1000)])} />);
    expect(await screen.findByTestId('run-comparison-none')).toBeInTheDocument();
  });

  // The analytics read has its own permission; a viewer without it still sees efficiency.
  it('names a missing analytics permission and still shows latency', async () => {
    server.use(http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    mockHistory({ previous: false });
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), [row('2', 'a', 80, 400)])} />);
    expect(await screen.findByTestId('run-consumption-gap')).toHaveTextContent('analytics permission');
    expect(screen.getByTestId('run-efficiency-p50')).toHaveTextContent('400 ms');
    expect(screen.getByTestId('run-efficiency-cost')).toHaveTextContent('not priced');
  });

  it('says a run from before attribution has no figures rather than showing zero', async () => {
    server.use(http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () =>
      HttpResponse.json({ run_id: '2', application_id: '00000042-0000-4000-8001-000000000000', application_version_id: '00000009-0000-4000-8001-000000000000', status: 'finished', created_by: '00000001-0000-4000-8001-000000000000', created_at: '2026-11-02T00:00:00Z', available: false, unavailable_reason: 'before_attribution' })));
    mockHistory({ previous: false });
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), [row('2', 'a', 80)])} />);
    expect(await screen.findByTestId('run-consumption-gap')).toHaveTextContent('before consumption was recorded');
    expect(screen.queryByTestId('run-consumption-total')).toBeNull();
    // No latency was recorded for this run either.
    expect(screen.getByTestId('run-efficiency-p50')).toHaveTextContent('not recorded');
  });

  it('shows nothing while the run is still active', () => {
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2', { status: 'running' }), [])} />);
    expect(screen.queryByTestId('run-insights')).toBeNull();
  });

  it('judges each row, flags a slower run and names a newly timed out case', async () => {
    server.use(http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json(analytics())));
    mockHistory();
    // The reference ran cases a and b at 2 s and 3 s. This run took 22 s and 30 s, and case b timed out.
    renderWithEvaluationProviders(
      <RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), [row('2', 'a', 80, 22_000), row('2', 'b', 70, 30_000, true)])} />,
    );

    await waitFor(() => expect(screen.getByTestId('run-comparison-slower')).toHaveTextContent('Slower than reference'));
    expect(screen.getByTestId('run-comparison-newly-timed-out')).toHaveTextContent('Newly timed out: #b');
    // Case b is left out of latency: 1 of 2 cases judged, which is under the rule's 2 of 2.
    expect(screen.getByTestId('run-comparison-verdict-p50')).toHaveTextContent('Not comparable');
  });

  it('says Not comparable when the runs share too few cases', async () => {
    server.use(http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () => HttpResponse.json(analytics())));
    mockHistory();
    const cases = ['x', 'y', 'z'].map((id) => row('2', id, 70, 40_000));
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), cases)} />);

    expect(await screen.findByTestId('run-comparison-too-few')).toHaveTextContent('Only 0 of 3 cases match the reference');
    expect(screen.getByTestId('run-comparison-verdict-p50')).toHaveTextContent('Not comparable');
    expect(screen.getByTestId('run-comparison-only-one')).toHaveTextContent('5 case(s) ran in only one');
    expect(screen.queryByTestId('run-comparison-slower')).toBeNull();
  });

  it('shows one verdict per run limit and a badge naming every limit that is over', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json(analytics({
          agent: figures(698, 0.0041),
          by_case: [
            { case_id: 'a', agent: figures(400, 0.002), judge: figures(0, 0) },
            { case_id: 'b', agent: figures(298, 0.0021), judge: figures(0, 0) },
          ],
        }))),
    );
    mockHistory({ previous: false });
    const limited = run('2', {
      limit_reached: 'cost',
      snapshot: { limits: { token_limit_per_case: 300, token_limit_per_run: 1000, cost_limit_per_run: 0.002, on_run_limit: 'report' } },
    });
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(limited, [row('2', 'a', 80, 100), row('2', 'b', 70, 100)])} />);

    await waitFor(() => expect(screen.getByTestId('run-limit-verdict-tokensPerCase')).toHaveTextContent('Over limit'));
    expect(screen.getByTestId('run-limit-tokensPerCase')).toHaveTextContent('1 of 2 cases over');
    expect(screen.getByTestId('run-limit-verdict-tokensPerRun')).toHaveTextContent('Within');
    expect(screen.getByTestId('run-limit-costPerRun')).toHaveTextContent('reported only');
    expect(screen.getByTestId('run-limits-over')).toHaveTextContent('Over budget: Per case · tokens, Per run · cost');
  });

  const settling = { state: 'evaluation.cost_settling', expected_calls: 4, billed_calls: 1 };
  const settled = (nano: number) => ({ state: 'evaluation.cost_settled', expected_calls: 4, billed_calls: 4, billed_nano_usd: nano });

  it('shows the billed cost beside the estimate, and per case and agent', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json(analytics({
          settlement: settled(300_000_000), agent_settlement: settled(200_000_000), judge_settlement: settled(100_000_000),
          by_case: [{
            case_id: 'b', agent: figures(800, 0.4), judge: figures(200, 0.1), agent_settlement: settled(200_000_000), judge_settlement: settled(100_000_000),
            by_agent: [
              { agent_depth: 0, models: ['model-a'], llm_calls: 1, tool_calls: 1, prompt_tokens: 300, completion_tokens: 200, total_tokens: 500, billed_nano_usd: 150_000_000 },
              { agent_depth: 1, agent_name: 'researcher', models: ['model-b'], llm_calls: 1, tool_calls: 0, prompt_tokens: 200, completion_tokens: 100, total_tokens: 300, billed_nano_usd: 50_000_000 },
            ],
          }],
        }))),
    );
    mockHistory({ previous: false });
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), [row('2', 'b', 70, 5000, true)])} />);

    expect(await screen.findByTestId('run-consumption-total-billed')).toHaveTextContent(`Settled: ${formatCost(0.3)} billed`);
    expect(screen.getByTestId('run-consumption-total')).toHaveTextContent(`${formatCost(0.5)} estimated`);
    expect(screen.getByTestId('run-efficiency-cost')).toHaveTextContent(formatCost(0.3));
    // The timed-out case has its own usage, split by agent.
    expect(screen.getByTestId('case-usage-b')).toHaveTextContent('ended at the time limit');
    expect(screen.getByTestId('case-usage-total-b')).toHaveTextContent('1,000 tokens');
    expect(screen.getByTestId('case-usage-agent-b')).toHaveTextContent('400 input, 400 output tokens');
    expect(screen.getByTestId('case-usage-judge-b')).toHaveTextContent(`Settled: ${formatCost(0.1)} billed`);
    const agents = screen.getByTestId('case-usage-agents-b');
    expect(agents).toHaveTextContent('The agent itself');
    expect(agents).toHaveTextContent('Sub-agent researcher');
    expect(agents).toHaveTextContent(formatCost(0.05));
  });

  it('says Settling, with no amount, while calls are not billed yet', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json(analytics({ settlement: settling, agent_settlement: settling, judge_settlement: settled(0) }))),
    );
    mockHistory({ previous: false });
    const limited = run('2', { limit_reached: 'cost', snapshot: { limits: { cost_limit_per_run: 0.002, on_run_limit: 'stop' } } });
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(limited, [row('2', 'a', 80, 100)])} />);

    expect(await screen.findByTestId('run-consumption-total-billed')).toHaveTextContent('Settling: 1 of 4 calls billed');
    expect(screen.getByTestId('run-efficiency-cost')).toHaveTextContent('Settling');
    expect(screen.getByTestId('run-limit-verdict-costPerRun')).toHaveTextContent('Unknown');
    expect(screen.getByTestId('run-limit-costPerRun')).toHaveTextContent('still settling');
    expect(screen.queryByTestId('run-limits-over')).toBeNull();
  });

  it('says why a billed cost is unknown', async () => {
    const unknown = { state: 'evaluation.cost_unknown', reason: 'evaluation.cost_calls_missing', expected_calls: 0, billed_calls: 0 };
    server.use(
      http.get(`${BASE}/elitea_core/eval_run_analytics/prompt_lib/:projectId/:runId`, () =>
        HttpResponse.json(analytics({ settlement: unknown, agent_settlement: unknown, judge_settlement: settled(0) }))),
    );
    mockHistory({ previous: false });
    renderWithEvaluationProviders(<RunInsights projectId={'00000001-0000-4000-8001-000000000000'} dimensionNames={names} scorecard={scorecard(run('2'), [row('2', 'a', 80, 100)])} />);

    expect(await screen.findByTestId('run-consumption-total-billed')).toHaveTextContent('Unknown: the request log does not have every model call');
    expect(screen.getByTestId('run-consumption-total-billed')).not.toHaveTextContent('$');
  });
});
