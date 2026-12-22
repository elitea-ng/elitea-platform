/**
 * The arithmetic behind a run's insights (issue 2011, step A): per-case
 * latency, the efficiency strip and the consumption summary (the comparison with the
 * previous run is in `runComparison.ts`).
 *
 * ABSENCE IS NOT ZERO. Every figure here is `undefined` when its input is
 * missing: a run scored before the release that records latency has no
 * `agent_latency_ms`, and reporting a p50 of 0 ms for it would claim the agent
 * answered instantly. Callers render `undefined` as "not recorded".
 */
import type { AnalyticsEvaluationRun, EvalRunResult } from '@/shared/api/generated/model';

import { costOf, type CostFigure } from './settledCost';

/** One case's agent turn, as the orchestrator recorded it in the result evidence. */
interface CaseTurn {
  readonly caseId: string;
  readonly latencyMs: number | undefined;
  /**
   * Duration of the last model step of the run's own agent (issue 4149);
   * `undefined` is Unknown: the step is missing, or the run did not record it.
   */
  readonly finalAnswerMs: number | undefined;
  readonly timedOut: boolean;
}

function duration(evidence: Record<string, unknown> | undefined, key: string): number | undefined {
  const value = evidence?.[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined;
}

/**
 * One turn per case. The agent turn runs once per case and its facts are stored
 * on every result row of that case, so rows are collapsed by case id.
 */
export function caseTurns(results: readonly EvalRunResult[]): CaseTurn[] {
  const turns = new Map<string, CaseTurn>();
  for (const result of results) {
    if (turns.has(result.dataset_case_id)) continue;
    const evidence: Record<string, unknown> | undefined = result.evidence;
    turns.set(result.dataset_case_id, {
      caseId: result.dataset_case_id,
      latencyMs: duration(evidence, 'agent_latency_ms'),
      finalAnswerMs: duration(evidence, 'final_answer_ms'),
      timedOut: evidence?.['agent_timed_out'] === true,
    });
  }
  return [...turns.values()];
}

/** Nearest-rank percentile of an unsorted list; `undefined` for an empty one. */
export function percentile(values: readonly number[], fraction: number): number | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((left, right) => left - right);
  const rank = Math.max(1, Math.ceil(fraction * sorted.length));
  return sorted[Math.min(rank, sorted.length) - 1];
}

export interface Efficiency {
  /** Cases that carry a recorded latency. */
  readonly measuredCases: number;
  readonly totalCases: number;
  readonly p50Ms: number | undefined;
  readonly p95Ms: number | undefined;
  /** Over the cases that did not time out and whose final model step is known. */
  readonly finalAnswerP50Ms: number | undefined;
  readonly finalAnswerCases: number;
  readonly timeouts: number;
  readonly tokensPerCase: number | undefined;
  /** `undefined` when the run's figures could not be read. */
  readonly costPerCase: CostFigure | undefined;
}

function perCase(cost: CostFigure, cases: number): CostFigure {
  return { ...cost, usd: cost.usd === undefined ? undefined : cost.usd / cases };
}

export function summarizeEfficiency(
  turns: readonly CaseTurn[],
  analytics: AnalyticsEvaluationRun | undefined,
): Efficiency {
  const latencies = turns.flatMap((turn) => (turn.latencyMs === undefined ? [] : [turn.latencyMs]));
  const answers = turns.flatMap((turn) => (turn.timedOut || turn.finalAnswerMs === undefined ? [] : [turn.finalAnswerMs]));
  const cases = turns.length;
  const totals = analytics?.available === true ? analytics.totals : undefined;
  return {
    measuredCases: latencies.length,
    totalCases: cases,
    p50Ms: percentile(latencies, 0.5),
    p95Ms: percentile(latencies, 0.95),
    finalAnswerP50Ms: percentile(answers, 0.5),
    finalAnswerCases: answers.length,
    timeouts: turns.filter((turn) => turn.timedOut).length,
    tokensPerCase: totals !== undefined && cases > 0 ? Math.round(totals.total_tokens / cases) : undefined,
    costPerCase: totals !== undefined && cases > 0 ? perCase(costOf(analytics?.settlement, totals), cases) : undefined,
  };
}

/** Average normalised score per dimension over the `ok` rows. */
export function dimensionAverages(results: readonly EvalRunResult[]): Map<string, number> {
  const sums = new Map<string, { total: number; count: number }>();
  for (const result of results) {
    if (result.status !== 'ok' || result.normalized_score === null || result.normalized_score === undefined) continue;
    const entry = sums.get(result.dimension_id) ?? { total: 0, count: 0 };
    entry.total += result.normalized_score;
    entry.count += 1;
    sums.set(result.dimension_id, entry);
  }
  return new Map([...sums].map(([id, { total, count }]) => [id, total / count]));
}
