/**
 * A run compared with the previous scored run of the same suite (issues 4152,
 * 4150, 4151, 4153).
 *
 * THE RUNS ARE JOINED BY DATASET CASE. A run that excluded some cases measures
 * a different set than its reference, so subtracting run-level figures would
 * report the case set as a change in the agent. Every figure is taken over the
 * cases BOTH runs ran (the matched cases): latency percentiles, agent tokens,
 * agent cost and tool calls. The verdicts come from `judgeChange`, one rule for
 * every row.
 *
 * A run that matched too few cases is not judged: its rows read Not comparable
 * and say why. A case that timed out only in this run is named and left out of
 * the latency rows, because its latency is the timeout and not an answer time.
 *
 * ABSENCE IS NOT ZERO. A case with no recorded value, a cost with an unpriced
 * call and a figure the analytics could not give are left out or make the row
 * Not comparable; none of them is read as 0 or as "unchanged". The cost row uses
 * the billed cost (issue 4142): while either run is settling it has no verdict.
 *
 * The final-answer time (issue 4149) follows the latency rules: the same noise
 * band, the matched cases only, and no case that timed out in either run. It
 * does not set the "Slower" badge, which stays on the whole latency.
 */
import type { AnalyticsEvaluationRun, EvalRun, EvalRunResult } from '@/shared/api/generated/model';

import { caseTurns, dimensionAverages, percentile } from './runInsights';
import { COUNT_NOISE, LATENCY_NOISE, enoughCases, judgeChange, notComparable, type Change, type NoiseRule } from './runVerdict';
import { headlineRuleOf } from './scorecardSummary';
import { costOf, isSettling } from './settledCost';
import { summarizeTrajectory } from './trajectory';
import type { VersionId } from '@elitea/client-core/ids';

export type MetricKey = 'p50' | 'p95' | 'finalAnswer' | 'tokens' | 'cost' | 'toolCalls';

/** Why a row has no verdict. */
type NotComparableReason =
  /** Too few matched cases to judge the row. */
  | 'too_few_cases'
  /** No matched case has a recorded value on both sides. */
  | 'no_values'
  /** The billed cost of a matched case is not known. */
  | 'unknown_cost'
  /** One of the runs still waits for its usage ledger rows. */
  | 'settling_cost'
  /** The analytics could not give the figure, or cut the per-case list. */
  | 'not_recorded';

export interface MetricRow {
  readonly key: MetricKey;
  readonly change: Change;
  /** Matched cases the row's figures cover. */
  readonly judged: number;
  /** Matched cases left out of this row (no value, or newly timed out for latency). */
  readonly leftOut: number;
  readonly reason: NotComparableReason | undefined;
}

interface DimensionDelta {
  readonly dimensionId: string;
  readonly current: number;
  readonly previous: number;
  readonly delta: number;
}

export interface RunComparison {
  readonly previousRunId: string;
  /** What the delta is against: the run's mode, agent version and start, for the card to name. */
  readonly previousMode: EvalRun['execution_mode'];
  readonly previousVersionId: VersionId | undefined;
  readonly previousStartedAt: string | undefined;
  readonly headline: number | undefined;
  /** Both runs ran exactly the same cases, so the overall score is comparable. */
  readonly sameCases: boolean;
  /**
   * The two runs scored with different dimensions, weights or targets (a suite
   * can override them, issue 4140), so the overall score is not compared. Each
   * dimension's own average still is.
   */
  readonly scoringDiffers: boolean;
  readonly dimensions: readonly DimensionDelta[];
  /** Cases of this run that the reference also ran. */
  readonly matchedCases: number;
  /** Cases of this run. */
  readonly totalCases: number;
  /** Cases that ran in only one of the two runs. */
  readonly onlyInOne: number;
  /** Matched cases that timed out in this run and not in the reference. */
  readonly newlyTimedOut: readonly string[];
  /** The overlap is too small to judge: the rows say Not comparable. */
  readonly tooFewMatched: boolean;
  readonly rows: readonly MetricRow[];
  /** Latency p50 or p95 is Worse, or a case newly timed out. */
  readonly slower: boolean;
}

export interface Side {
  readonly run: EvalRun;
  readonly results: readonly EvalRunResult[];
  readonly analytics: AnalyticsEvaluationRun | undefined;
}

/** One side's per-case values of one metric. */
interface CaseValues {
  readonly values: ReadonlyMap<string, number>;
  /** Cases whose figure is Unknown (an unpriced model call). */
  readonly unknown: ReadonlySet<string>;
  /** Set when the whole metric could not be read for this side. */
  readonly blocked: NotComparableReason | undefined;
}

const NONE: ReadonlySet<string> = new Set();

function blockedValues(reason: NotComparableReason): CaseValues {
  return { values: new Map(), unknown: NONE, blocked: reason };
}

function turnValues(results: readonly EvalRunResult[], pick: 'latencyMs' | 'finalAnswerMs'): CaseValues {
  const values = new Map<string, number>();
  for (const turn of caseTurns(results)) {
    const value = turn[pick];
    if (value !== undefined) values.set(turn.caseId, value);
  }
  return { values, unknown: NONE, blocked: undefined };
}

/** Per-case agent figures from the analytics; absent when the read is not whole. */
function analyticsValues(analytics: AnalyticsEvaluationRun | undefined, pick: 'tokens' | 'cost'): CaseValues {
  if (analytics?.available !== true || analytics.by_case === undefined || analytics.by_case_truncated === true) {
    return blockedValues('not_recorded');
  }
  if (pick === 'cost' && isSettling(analytics.agent_settlement)) return blockedValues('settling_cost');
  const values = new Map<string, number>();
  const unknown = new Set<string>();
  for (const entry of analytics.by_case) {
    if (pick === 'tokens') {
      values.set(entry.case_id, entry.agent.total_tokens);
      continue;
    }
    const cost = costOf(entry.agent_settlement, entry.agent);
    if (cost.usd !== undefined) values.set(entry.case_id, cost.usd);
    else if (cost.state !== 'estimate' || entry.agent.unpriced_calls > 0) unknown.add(entry.case_id);
  }
  return { values, unknown, blocked: undefined };
}

function toolCallValues(results: readonly EvalRunResult[]): CaseValues {
  const summary = summarizeTrajectory(results);
  if (summary === undefined) return blockedValues('not_recorded');
  return {
    values: new Map(summary.cases.map((entry) => [entry.caseId, entry.toolCalls])),
    unknown: NONE,
    blocked: undefined,
  };
}

interface RowInput {
  readonly key: MetricKey;
  readonly rule: NoiseRule;
  readonly current: CaseValues;
  readonly previous: CaseValues;
  readonly reduce: (values: readonly number[]) => number | undefined;
  /** Matched cases left out of this row whatever their values. */
  readonly excluded: ReadonlySet<string>;
}

function sum(values: readonly number[]): number | undefined {
  return values.length === 0 ? undefined : values.reduce((total, value) => total + value, 0);
}

function blockedRow(key: MetricKey, reason: NotComparableReason, matched: number, judged = 0): MetricRow {
  return { key, change: notComparable(), judged, leftOut: matched - judged, reason };
}

function buildRow(input: RowInput, matched: readonly string[], total: number): MetricRow {
  const { key, current, previous } = input;
  if (!enoughCases(matched.length, total)) return blockedRow(key, 'too_few_cases', matched.length);
  const blocked = current.blocked ?? previous.blocked;
  if (blocked !== undefined) return blockedRow(key, blocked, matched.length);
  if (matched.some((id) => current.unknown.has(id) || previous.unknown.has(id))) {
    return blockedRow(key, 'unknown_cost', matched.length);
  }
  const judged = matched.filter(
    (id) => !input.excluded.has(id) && current.values.has(id) && previous.values.has(id),
  );
  if (judged.length === 0) return blockedRow(key, 'no_values', matched.length);
  if (!enoughCases(judged.length, total)) return blockedRow(key, 'too_few_cases', matched.length, judged.length);
  const now = input.reduce(judged.flatMap((id) => current.values.get(id) ?? []));
  const before = input.reduce(judged.flatMap((id) => previous.values.get(id) ?? []));
  return {
    key,
    change: judgeChange(now, before, input.rule),
    judged: judged.length,
    leftOut: matched.length - judged.length,
    reason: undefined,
  };
}

function metricInputs(current: Side, previous: Side, timedOut: ReadonlySet<string>): RowInput[] {
  const latencyNow = turnValues(current.results, 'latencyMs');
  const latencyBefore = turnValues(previous.results, 'latencyMs');
  const isAgentRun = current.run.execution_mode === 'runtime_plane';
  const p50 = (values: readonly number[]): number | undefined => percentile(values, 0.5);
  const p95 = (values: readonly number[]): number | undefined => percentile(values, 0.95);
  const inputs: RowInput[] = [
    { key: 'p50', rule: LATENCY_NOISE, current: latencyNow, previous: latencyBefore, reduce: p50, excluded: timedOut },
    { key: 'p95', rule: LATENCY_NOISE, current: latencyNow, previous: latencyBefore, reduce: p95, excluded: timedOut },
    // The final model step is known only when the cases ran as agent runs.
    ...(isAgentRun
      ? [
          {
            key: 'finalAnswer' as const,
            rule: LATENCY_NOISE,
            current: turnValues(current.results, 'finalAnswerMs'),
            previous: turnValues(previous.results, 'finalAnswerMs'),
            reduce: p50,
            excluded: timedOut,
          },
        ]
      : []),
    {
      key: 'tokens',
      rule: COUNT_NOISE,
      current: analyticsValues(current.analytics, 'tokens'),
      previous: analyticsValues(previous.analytics, 'tokens'),
      reduce: sum,
      excluded: NONE,
    },
    {
      key: 'cost',
      rule: COUNT_NOISE,
      current: analyticsValues(current.analytics, 'cost'),
      previous: analyticsValues(previous.analytics, 'cost'),
      reduce: sum,
      excluded: NONE,
    },
  ];
  // Tool calls exist only when the cases ran as agent runs.
  if (isAgentRun) {
    inputs.push({
      key: 'toolCalls',
      rule: COUNT_NOISE,
      current: toolCallValues(current.results),
      previous: toolCallValues(previous.results),
      reduce: sum,
      excluded: NONE,
    });
  }
  return inputs;
}

/** Dimension averages over the matched cases only: a changed case set is not a changed agent. */
function compareDimensions(current: Side, previous: Side, matched: ReadonlySet<string>): DimensionDelta[] {
  const only = (results: readonly EvalRunResult[]): EvalRunResult[] => results.filter((result) => matched.has(result.dataset_case_id));
  const now = dimensionAverages(only(current.results));
  const before = dimensionAverages(only(previous.results));
  const dimensions: DimensionDelta[] = [];
  for (const [dimensionId, value] of now) {
    const old = before.get(dimensionId);
    if (old !== undefined) dimensions.push({ dimensionId, current: value, previous: old, delta: value - old });
  }
  return dimensions;
}

/** What a run scored with, from its frozen snapshot: dimension, weight, target and comparison. */
function scoringOf(run: EvalRun): string {
  return JSON.stringify(
    (run.snapshot?.bindings ?? [])
      .map((binding) => [binding.dimension_id, binding.weight ?? null, binding.target ?? null, binding.target_operator ?? ''] as const)
      .sort((a, b) => String(a[0]).localeCompare(String(b[0]))),
  );
}

/**
 * Two runs that scored with different weights or targets must not compare as
 * equal: the same answers give a different overall score under different
 * weights, so the difference would be the settings, not the agent. A run with
 * no bindings (stored before snapshots carried them) has nothing to differ on.
 */
function scoringDiffers(current: EvalRun, previous: EvalRun): boolean {
  const now = current.snapshot?.bindings ?? [];
  const before = previous.snapshot?.bindings ?? [];
  if (now.length === 0 || before.length === 0) return false;
  return scoringOf(current) !== scoringOf(previous);
}

function headlineDelta(current: EvalRun, previous: EvalRun, sameCases: boolean): number | undefined {
  // The headline is the server's figure over every case of the run. It cannot
  // be cut to the matched cases here, so it is compared only when both runs
  // ran exactly the same cases.
  if (!sameCases) return undefined;
  // Two headlines made by different rules (weighted for a run started after
  // issue 4146, the plain mean before) are not a like-for-like change: the
  // difference would be the rule, not the agent. No delta is better than
  // a wrong one; the dimension averages stay comparable.
  if (headlineRuleOf(current) !== headlineRuleOf(previous)) return undefined;
  if (scoringDiffers(current, previous)) return undefined;
  const now = current.headline_score;
  const before = previous.headline_score;
  return now === null || now === undefined || before === null || before === undefined ? undefined : now - before;
}

/** Cases that timed out in this run and did not in the reference, among the matched ones. */
function newlyTimedOutOf(current: readonly EvalRunResult[], previous: readonly EvalRunResult[], matched: readonly string[]): string[] {
  const before = new Map(caseTurns(previous).map((turn) => [turn.caseId, turn.timedOut]));
  const now = new Map(caseTurns(current).map((turn) => [turn.caseId, turn.timedOut]));
  return matched.filter((id) => now.get(id) === true && before.get(id) === false);
}

function timedOutIds(results: readonly EvalRunResult[]): string[] {
  return caseTurns(results).flatMap((turn) => (turn.timedOut ? [turn.caseId] : []));
}

export function compareRuns(current: Side, previous: Side): RunComparison {
  const nowIds = caseTurns(current.results).map((turn) => turn.caseId);
  const beforeIds = new Set(caseTurns(previous.results).map((turn) => turn.caseId));
  const matched = nowIds.filter((id) => beforeIds.has(id));
  const total = nowIds.length;
  const newlyTimedOut = newlyTimedOutOf(current.results, previous.results, matched);
  // A timeout is not an answer time: a case that timed out on either side is out of latency.
  const timedOut = new Set([...timedOutIds(current.results), ...timedOutIds(previous.results)]);
  const rows = metricInputs(current, previous, timedOut).map((input) => buildRow(input, matched, total));
  return {
    previousRunId: previous.run.id,
    previousMode: previous.run.execution_mode,
    previousVersionId: previous.run.application_version_id ?? undefined,
    previousStartedAt: previous.run.started_at ?? previous.run.created_at,
    headline: headlineDelta(current.run, previous.run, matched.length === nowIds.length && matched.length === beforeIds.size),
    sameCases: matched.length === nowIds.length && matched.length === beforeIds.size,
    scoringDiffers: scoringDiffers(current.run, previous.run),
    dimensions: compareDimensions(current, previous, new Set(matched)),
    matchedCases: matched.length,
    totalCases: total,
    onlyInOne: nowIds.length + beforeIds.size - 2 * matched.length,
    newlyTimedOut,
    tooFewMatched: !enoughCases(matched.length, total),
    rows,
    slower:
      (!enoughCases(matched.length, total) ? false : newlyTimedOut.length > 0) ||
      rows.some((row) => (row.key === 'p50' || row.key === 'p95') && row.change.verdict === 'worse'),
  };
}
