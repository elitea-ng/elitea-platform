/**
 * Whether this release can score a dimension, and why not (issue 4128, the
 * interim).
 *
 * A run scores a dimension with the AI judge or a reviewer. The Code engine
 * (validation code) is not run by this release, so a dimension that allows ONLY
 * the code engine can never be scored. The Library says so on the dimension and
 * the run form says why it is left out of "Score against", instead of leaving
 * it out with no reason.
 */
import { t } from '@/shared/i18n';

import { EVAL_ENGINE, type EvalDimension } from '../model/types';

/** True when a run of this release can score the dimension: it allows the AI judge or a human. */
export function isScorableByThisRelease(dimension: EvalDimension): boolean {
  return (
    dimension.allowed_engines.includes(EVAL_ENGINE.ai) ||
    dimension.allowed_engines.includes(EVAL_ENGINE.human) ||
    dimension.allowed_engines.includes(EVAL_ENGINE.path)
  );
}

/** Why a code-only dimension is not scored. */
export function codeOnlyReason(): string {
  return t(
    'features.agentEvaluation.codeOnly.reason',
    'Only the Code engine can score this dimension, and this release cannot run validation code yet, so no run scores it.',
  );
}

/** Splits a library into the dimensions a run can score and the ones it cannot. */
export function splitByScorability(dimensions: readonly EvalDimension[] | undefined): {
  readonly runnable: readonly EvalDimension[];
  readonly unscored: readonly EvalDimension[];
} {
  const all = dimensions ?? [];
  return {
    runnable: all.filter(isScorableByThisRelease),
    unscored: all.filter((entry) => !isScorableByThisRelease(entry)),
  };
}
