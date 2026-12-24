/**
 * What the next run is likely to cost, from what earlier runs used (issue
 * 4136).
 *
 * MEASURED, NOT MODELLED. The figures are the recorded usage of finished runs
 * that did the same work: the same dataset, the same way of running a case and
 * the same AI judges. The newest one gives the estimate, scaled by the number
 * of cases; the others give the range. With no such run there is no estimate:
 * a price list alone cannot say how many tokens an agent will use.
 *
 * THE COST IS THE ONE THE RUN'S OWN CARD SHOWS (issue 4142): the billed cost
 * once it is settled. A run that is settling or has an unknown billed cost gives
 * no cost here either; the catalogue sum is not put in its place.
 *
 * UNKNOWN IS NOT ZERO. Tokens are still shown for a run with an unknown cost.
 */
import type { AnalyticsEvaluationRun, EvalRun, EvalSuite } from '@/shared/api/generated/model';

import { EVAL_ENGINE, type EvalDimension } from '../model/types';
import { costOf, type CostFigure } from './settledCost';
import type { VersionId } from '@elitea/client-core/ids';

/** How many comparable runs are read: one gives the estimate, the rest its range. */
const MAX_COMPARABLE_RUNS = 5;

/** The run the form describes now. */
export interface EstimateRequest {
  readonly datasetId: string;
  /** Cases the run would execute: the ones that are not excluded. */
  readonly caseCount: number;
  readonly mode: EvalRun['execution_mode'];
  /** The dimensions the AI judge scores. A human dimension makes no model call. */
  readonly judgedDimensionIds: readonly string[];
  readonly versionId: VersionId | undefined;
}

/** A lowest and a highest figure over several runs. */
export interface EstimateRange {
  readonly low: number;
  readonly high: number;
  /** How many runs it covers: a run with an unknown cost is not in the cost range. */
  readonly runs: number;
}

export interface RunEstimate {
  readonly caseCount: number;
  readonly basisRunId: string;
  /** The basis run scored a version other than the one the form would run. */
  readonly otherVersion: boolean;
  readonly judged: boolean;
  readonly tokens: number;
  readonly tokenRange: EstimateRange | undefined;
  /** `undefined` when the cost of the basis run is not known: unknown, not free. */
  readonly cost: number | undefined;
  /** The basis run's own cost figure: why there is no cost. */
  readonly basisCost: CostFigure;
  readonly costRange: EstimateRange | undefined;
}

export type EstimateState =
  | { readonly kind: 'incomplete' | 'loading' | 'noRuns' | 'forbidden' | 'noUsage' }
  | { readonly kind: 'ready'; readonly estimate: RunEstimate };

/** One comparable run's usage read. */
export interface UsageRead {
  readonly status: 'pending' | 'error' | 'success';
  readonly forbidden: boolean;
  readonly analytics: AnalyticsEvaluationRun | undefined;
}

interface Selection {
  readonly dataset: { readonly id: string; readonly active_case_count: number } | undefined;
  readonly dimensionIds: readonly string[];
  readonly dimensions: readonly EvalDimension[];
  readonly mode: string;
  readonly suite: EvalSuite | undefined;
  readonly versionId: VersionId | undefined;
}

/** What the form would start, or `undefined` while it is not complete. */
export function estimateRequest(selection: Selection): EstimateRequest | undefined {
  const { dataset, dimensionIds, dimensions, mode, suite, versionId } = selection;
  if (dataset === undefined || dataset.active_case_count <= 0 || dimensionIds.length === 0) return undefined;
  // The server's own order: the run's mode, else the saved limits', else one model call.
  const asked = mode === '' ? suite?.execution_mode : mode;
  return {
    datasetId: dataset.id,
    caseCount: dataset.active_case_count,
    mode: asked === 'runtime_plane' ? 'runtime_plane' : 'predict_blocking',
    judgedDimensionIds: dimensions
      .filter((entry) => dimensionIds.includes(entry.id) && entry.allowed_engines.includes(EVAL_ENGINE.ai))
      .map((entry) => entry.id),
    versionId,
  };
}

function judgedBy(run: EvalRun): string[] {
  return (run.snapshot?.bindings ?? []).flatMap((binding) =>
    binding.dimension_id !== undefined && (binding.engine ?? EVAL_ENGINE.ai) === EVAL_ENGINE.ai
      ? [binding.dimension_id]
      : [],
  );
}

function sameMembers(left: readonly string[], right: readonly string[]): boolean {
  const members = new Set(left);
  return members.size === new Set(right).size && right.every((entry) => members.has(entry));
}

/** The finished runs that did the same work, newest first. `runs` is the server's newest-first list. */
export function comparableRuns(runs: readonly EvalRun[], request: EstimateRequest): EvalRun[] {
  return runs
    .filter(
      (run) =>
        run.status === 'finished' &&
        run.dataset_id === request.datasetId &&
        run.execution_mode === request.mode &&
        run.progress.total > 0 &&
        run.progress.done === run.progress.total &&
        sameMembers(judgedBy(run), request.judgedDimensionIds),
    )
    .slice(0, MAX_COMPARABLE_RUNS);
}

interface Measured {
  readonly run: EvalRun;
  readonly tokens: number;
  readonly figure: CostFigure;
  readonly cost: number | undefined;
}

function measure(run: EvalRun, analytics: AnalyticsEvaluationRun | undefined, caseCount: number): Measured | undefined {
  const totals = analytics?.available === true ? analytics.totals : undefined;
  if (totals === undefined || totals.llm_calls <= 0) return undefined;
  const scale = caseCount / run.progress.total;
  const figure = costOf(analytics?.settlement, totals);
  return {
    run,
    tokens: Math.round(totals.total_tokens * scale),
    figure,
    cost: figure.usd === undefined ? undefined : figure.usd * scale,
  };
}

function rangeOf(values: readonly number[]): EstimateRange | undefined {
  if (values.length < 2) return undefined;
  const range = { low: Math.min(...values), high: Math.max(...values), runs: values.length };
  return range.low === range.high ? undefined : range;
}

/** The estimate from the comparable runs and their usage reads, given in the same order. */
export function estimateFrom(
  request: EstimateRequest,
  candidates: readonly EvalRun[],
  reads: readonly UsageRead[],
): EstimateState {
  if (candidates.length === 0) return { kind: 'noRuns' };
  if (reads.some((read) => read.status === 'pending')) return { kind: 'loading' };
  const measured = candidates.flatMap((run, index) => measure(run, reads[index]?.analytics, request.caseCount) ?? []);
  const [basis] = measured;
  if (basis === undefined) return { kind: reads.every((read) => read.forbidden) ? 'forbidden' : 'noUsage' };
  return {
    kind: 'ready',
    estimate: {
      caseCount: request.caseCount,
      basisRunId: basis.run.id,
      otherVersion: (basis.run.application_version_id ?? undefined) !== request.versionId,
      judged: request.judgedDimensionIds.length > 0,
      tokens: basis.tokens,
      tokenRange: rangeOf(measured.map((entry) => entry.tokens)),
      cost: basis.cost,
      basisCost: basis.figure,
      costRange:
        basis.cost === undefined ? undefined : rangeOf(measured.flatMap((entry) => entry.cost ?? [])),
    },
  };
}
