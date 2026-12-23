/**
 * Whether a run can score a dimension on this deployment, and why not (issue
 * 4128).
 *
 * A run scores a dimension with the AI judge, a reviewer, or, for a dimension
 * that allows only the Code engine, its validation code in the code sandbox.
 * A deployment with no code sandbox cannot run that code, so a code-only
 * dimension can never be scored there. The Library says so on the dimension and
 * the run form says why it is left out of "Score against", instead of leaving
 * it out with no reason.
 */
import { isCodeSandboxAvailable, useRuntimeCapabilities } from '@/shared/api/runtimeCapabilities';
import { t } from '@/shared/i18n';

import { EVAL_ENGINE, type EvalDimension } from '../model/types';

/** Whether this deployment serves the code sandbox the Code engine runs in. True while the answer is not in. */
export function useCodeScoringAvailable(): boolean {
  return isCodeSandboxAvailable(useRuntimeCapabilities());
}

/**
 * True when a run can score the dimension: it allows the AI judge, a human or
 * the tool path check, or it allows the Code engine and the deployment has a
 * code sandbox.
 */
export function isScorable(dimension: EvalDimension, codeAvailable: boolean): boolean {
  if (
    dimension.allowed_engines.includes(EVAL_ENGINE.ai) ||
    dimension.allowed_engines.includes(EVAL_ENGINE.human) ||
    dimension.allowed_engines.includes(EVAL_ENGINE.path)
  ) {
    return true;
  }
  return codeAvailable && dimension.allowed_engines.includes(EVAL_ENGINE.code);
}

/** Why a code-only dimension is not scored. */
export function codeOnlyReason(): string {
  return t(
    'features.agentEvaluation.codeOnly.reason',
    'Only the Code engine can score this dimension, and this deployment has no code sandbox enabled, so no run scores it. Ask an administrator to enable the code sandbox, or add the AI or Human engine.',
  );
}

/** Splits a library into the dimensions a run can score and the ones it cannot. */
export function splitByScorability(
  dimensions: readonly EvalDimension[] | undefined,
  codeAvailable: boolean,
): {
  readonly runnable: readonly EvalDimension[];
  readonly unscored: readonly EvalDimension[];
} {
  const all = dimensions ?? [];
  return {
    runnable: all.filter((entry) => isScorable(entry, codeAvailable)),
    unscored: all.filter((entry) => !isScorable(entry, codeAvailable)),
  };
}
