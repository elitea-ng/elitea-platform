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
 * UNKNOWN IS NOT ZERO. A run with a call that has no catalogue price has an
 * unknown cost. Its tokens are still exact, so they are still shown.
 */
import type { AnalyticsEvaluationRun, EvalRun, EvalSuite } from '@/shared/api/generated/model';
import { formatSmallUsd } from '@/shared/lib/money';

import { EVAL_ENGINE, type EvalDimension } from '../model/types';
import { formatCost } from './insightsFormat';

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
  readonly versionId: number | undefined;
}

/** A lowest and a highest figure over several runs. */
export interface EstimateRange {
  readonly low: number;
  readonly high: number;
}

export interface RunEstimate {
  readonly caseCount: number;
  readonly basisRunId: string;
  /** The basis run scored a version other than the one the form would run. */
  readonly otherVersion: boolean;
  readonly judged: boolean;
  /** Comparable runs with recorded usage, the basis included. */
  readonly measuredRuns: number;
  readonly tokens: number;
  readonly tokenRange: EstimateRange | undefined;
  /** `undefined` when a call of the basis run has no price: unknown, not free. */
  readonly cost: number | undefined;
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
  readonly versionId: number | undefined;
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
  readonly cost: number | undefined;
}

function measure(run: EvalRun, analytics: AnalyticsEvaluationRun | undefined, caseCount: number): Measured | undefined {
  const totals = analytics?.available === true ? analytics.totals : undefined;
  if (totals === undefined || totals.llm_calls <= 0) return undefined;
  const scale = caseCount / run.progress.total;
  return {
    run,
    tokens: Math.round(totals.total_tokens * scale),
    // One unpriced call makes the sum a floor, not a cost.
    cost: totals.unpriced_calls > 0 || totals.total_cost === undefined ? undefined : totals.total_cost * scale,
  };
}

function rangeOf(values: readonly number[]): EstimateRange | undefined {
  if (values.length < 2) return undefined;
  const range = { low: Math.min(...values), high: Math.max(...values) };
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
      measuredRuns: measured.length,
      tokens: basis.tokens,
      tokenRange: rangeOf(measured.map((entry) => entry.tokens)),
      cost: basis.cost,
      costRange:
        basis.cost === undefined ? undefined : rangeOf(measured.flatMap((entry) => entry.cost ?? [])),
    },
  };
}

const CENT = 0.01;

/** Money of a run: four digits below a dollar, and never a non-zero amount shown as zero. */
export function formatRunMoney(value: number): string {
  return value < CENT ? formatSmallUsd(value) : formatCost(value);
}
