/**
 * The figures and the missed cases of the Enhance with AI Analysis step
 * (issue 4158).
 *
 * Everything here is read from the run's STORED results. Nothing comes from
 * the model's proposal, so the step can be checked against the scorecard and
 * is right also when the model fails or names no case.
 */
import type { EvalRun, EvalRunResult, EvalScorecard } from '@/shared/api/generated/model';

import { targetVerdict } from './scorecardSummary';

export interface MissedResult {
  readonly resultId: string;
  readonly caseId: string;
  readonly dimensionId: string;
  readonly dimensionName: string;
  /** The case input as the run stored it; `undefined` when the result kept none. */
  readonly input: string | undefined;
  /** Normalised, 0 to 100, as the scorecard shows it. */
  readonly score: number | undefined;
}

export interface RunAnalysis {
  /** Cases with at least one scored result. */
  readonly casesEvaluated: number;
  readonly casesTotal: number;
  /** Dimensions whose AVERAGE score misses their target. */
  readonly targetsMissed: number;
  /** Dimensions that have a target and at least one result decided against it. */
  readonly targetsDecided: number;
  /** Dimensions with at least one missed result. */
  readonly dimensionsWithGaps: number;
  /** The names behind `dimensionsWithGaps`, in the order they first miss. */
  readonly gapDimensionNames: readonly string[];
  /** Cases with at least one missed result. */
  readonly casesBelowTarget: number;
  /** The case ids behind `casesBelowTarget`, in the order they first miss. */
  readonly casesBelowTargetIds: readonly string[];
  readonly missed: readonly MissedResult[];
}

/** The server's rule (`EvaluateTargetMet`): on the dimension's own scale, not the normalised one. */
function meetsTarget(score: number, operator: string, target: number): boolean | undefined {
  switch (operator) {
    case '>=':
      return score >= target;
    case '>':
      return score > target;
    case '<=':
      return score <= target;
    case '<':
      return score < target;
    case '==':
      return score === target;
    default:
      return undefined;
  }
}

/** Whether each dimension's average meets its target; a dimension with nothing to decide is left out. */
function targetDecisions(run: EvalRun, results: readonly EvalRunResult[]): boolean[] {
  return (run.snapshot?.bindings ?? []).flatMap((binding) => {
    const { target, target_operator: operator, dimension_id: dimensionId } = binding;
    if (typeof target !== 'number' || operator === undefined) return [];
    const scores = results.flatMap((result) =>
      result.dimension_id === dimensionId && targetVerdict(result) !== undefined && typeof result.native_score === 'number'
        ? [result.native_score]
        : [],
    );
    if (scores.length === 0) return [];
    return meetsTarget(scores.reduce((sum, score) => sum + score, 0) / scores.length, operator, target) ?? [];
  });
}

function storedInput(result: EvalRunResult): string | undefined {
  const evidence: Record<string, unknown> | undefined = result.evidence;
  const input = evidence?.['input'];
  return typeof input === 'string' && input !== '' ? input : undefined;
}

export function analyseRun({ run, results }: Pick<EvalScorecard, 'run' | 'results'>): RunAnalysis {
  const missed = results
    .filter((result) => targetVerdict(result) === 'missed')
    .map((result) => ({
      resultId: result.id,
      caseId: result.dataset_case_id,
      dimensionId: result.dimension_id,
      dimensionName: run.snapshot?.dimensions?.[result.dimension_id]?.name ?? result.dimension_id,
      input: storedInput(result),
      score: result.normalized_score ?? undefined,
    }));
  const decisions = targetDecisions(run, results);
  const gapDimensionIds = [...new Set(missed.map((entry) => entry.dimensionId))];
  const belowTargetIds = [...new Set(missed.map((entry) => entry.caseId))];
  return {
    casesEvaluated: new Set(results.filter((entry) => entry.status === 'ok').map((entry) => entry.dataset_case_id)).size,
    casesTotal: run.progress.total,
    targetsMissed: decisions.filter((met) => !met).length,
    targetsDecided: decisions.length,
    dimensionsWithGaps: gapDimensionIds.length,
    gapDimensionNames: gapDimensionIds.map((id) => missed.find((entry) => entry.dimensionId === id)?.dimensionName ?? id),
    casesBelowTarget: belowTargetIds.length,
    casesBelowTargetIds: belowTargetIds,
    missed,
  };
}

/** The cases that missed one dimension's target, each once. */
export function casesMissing(analysis: RunAnalysis, dimensionId: string): string[] {
  return [
    ...new Set(analysis.missed.filter((entry) => entry.dimensionId === dimensionId).map((entry) => entry.caseId)),
  ];
}
