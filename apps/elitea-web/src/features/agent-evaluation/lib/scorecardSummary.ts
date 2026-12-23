/**
 * What a scorecard says about each result and each dimension (issues 4141,
 * 4146, 4165).
 *
 * The server already sends every figure here: `target_met` on each result, the
 * run snapshot's dimensions (names) and bindings (target, operator, weight),
 * `verdict.limit` on a result that ended without an answer, and the headline
 * rule the run was started under. This module only reads them, so the
 * scorecard can name a result's dimension, say Met or Missed, and say which
 * rule produced the headline.
 *
 * ABSENCE IS NOT A VERDICT. A result with no target, or that was not scored,
 * has no Met or Missed: it reads `undefined`, never "Missed".
 */
import type { EvalRun, EvalRunResult } from '@/shared/api/generated/model';

/** The headline rule the server names on a run started with the weighted rule. */
const HEADLINE_RULE_WEIGHTED = 'weighted_per_case';

/**
 * How the run's headline was computed: `weighted` for a run started under the
 * weighted rule (the weighted mean per case, then the mean of the cases), and
 * `plain` for a run stored before it, whose headline is the flat mean of every
 * score.
 */
export function headlineRuleOf(run: EvalRun): 'weighted' | 'plain' {
  return run.snapshot?.headline_rule === HEADLINE_RULE_WEIGHTED ? 'weighted' : 'plain';
}

/** Met or Missed against the dimension's target; `undefined` when there is no decision. */
export function targetVerdict(result: EvalRunResult): 'met' | 'missed' | undefined {
  if (result.status !== 'ok') return undefined;
  if (result.target_met === true) return 'met';
  if (result.target_met === false) return 'missed';
  return undefined;
}

/** The limit a result that ended without an answer ended at: `time`, `steps`, `usage` or `budget`. */
export function endedAtLimit(result: EvalRunResult): string | undefined {
  const limit = result.verdict?.['limit'];
  return typeof limit === 'string' && limit !== '' && limit !== 'case' ? limit : undefined;
}

/**
 * The reason text on a result, if it has one.
 *
 * The verdict is free-form jsonb, so `verdict.reason` and `verdict.error` are
 * both strings the server may write, and both are what a person reads: the
 * first explains a score, the second explains why there is none.
 */
export function resultReason(result: EvalRunResult): string | undefined {
  const verdict: Record<string, unknown> | undefined = result.verdict;
  if (verdict === undefined) return undefined;
  const reason = verdict['reason'] ?? verdict['error'];
  return typeof reason === 'string' && reason !== '' ? reason : undefined;
}

/** The element id of a result's row, so another view can move the focus to it. */
export function scorecardResultAnchor(resultId: string): string {
  return `scorecard-result-${resultId}`;
}

export interface DimensionSummary {
  readonly id: string;
  readonly name: string;
  /** The target as a person reads it, `>= 70`, or `undefined` when the binding has none. */
  readonly target: string | undefined;
  /** Mean normalised score of the scored results, or `undefined` when none was scored. */
  readonly average: number | undefined;
  readonly met: number;
  /** Results with a decision against the target: Met plus Missed. */
  readonly decided: number;
}

/** One row per dimension the run scored against, in binding order. */
export function summarizeDimensions(run: EvalRun, results: readonly EvalRunResult[]): DimensionSummary[] {
  const names = new Map(Object.entries(run.snapshot?.dimensions ?? {}).map(([id, entry]) => [id, entry.name ?? id]));
  return (run.snapshot?.bindings ?? []).flatMap((binding) => {
    const id = binding.dimension_id;
    if (id === undefined) return [];
    const own = results.filter((result) => result.dimension_id === id);
    const scores = own.flatMap((result) =>
      result.status === 'ok' && typeof result.normalized_score === 'number' ? [result.normalized_score] : [],
    );
    const verdicts = own.map(targetVerdict);
    const operator = binding.target_operator ?? '';
    return [
      {
        id,
        name: names.get(id) ?? id,
        target:
          binding.target === null || binding.target === undefined || operator === ''
            ? undefined
            : `${operator} ${binding.target}`,
        average:
          scores.length === 0
            ? undefined
            : Math.round((scores.reduce((sum, score) => sum + score, 0) / scores.length) * 100) / 100,
        met: verdicts.filter((verdict) => verdict === 'met').length,
        decided: verdicts.filter((verdict) => verdict !== undefined).length,
      },
    ];
  });
}
