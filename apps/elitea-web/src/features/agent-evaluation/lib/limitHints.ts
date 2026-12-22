/**
 * Hints under the run limits form that follow the limits typed (issue 4155).
 *
 * They state what the server does with the limits as typed, nothing more:
 * - A cost limit is an estimate from the price list. A model call with no price
 *   adds tokens and no cost, so a cost limit alone cannot stop a run it cannot
 *   measure; the run then says "Cost limit not checked".
 * - Only the run limits are affected by "Only report it". A per-case limit ends
 *   that case and the run goes on.
 */
import { t } from '@/shared/i18n';

import type { SuiteForm } from './suiteForm';

export interface LimitHints {
  readonly costs: string | undefined;
  readonly perCase: string | undefined;
  readonly whenReached: string;
}

function typed(value: string): boolean {
  return value.trim() !== '';
}

function costHint(form: SuiteForm): string | undefined {
  const anyCost = typed(form.costLimitPerCase) || typed(form.costLimitPerRun);
  if (!anyCost) return undefined;
  if (typed(form.tokenLimitPerRun)) {
    return t(
      'features.agentEvaluation.suites.hintCostWithTokens',
      'A cost limit is an estimate from the price list. A model call with no price adds no cost, so the tokens per run limit is the one that always holds.',
    );
  }
  return t(
    'features.agentEvaluation.suites.hintCostOnly',
    'A cost limit is an estimate from the price list. A model call with no price adds no cost, so with a cost limit alone the run may not stop and says the limit was not checked. Add a tokens per run limit to be sure it stops.',
  );
}

function perCaseHint(form: SuiteForm): string | undefined {
  if (!typed(form.tokenLimitPerCase) && !typed(form.costLimitPerCase)) return undefined;
  return t(
    'features.agentEvaluation.suites.hintPerCase',
    'A per-case limit ends that case, which is not scored further, and the run goes on. It does not stop the run.',
  );
}

function whenReachedHint(form: SuiteForm): string {
  if (!typed(form.tokenLimitPerRun) && !typed(form.costLimitPerRun)) {
    return t(
      'features.agentEvaluation.suites.hintNoRunLimit',
      'This applies only when a tokens per run or cost per run limit is set.',
    );
  }
  return form.onRunLimit === 'report'
    ? t(
        'features.agentEvaluation.suites.hintReport',
        'Only report it: the run finishes whatever it uses and records the limit it passed. Choose Stop the run to end it at the limit.',
      )
    : t(
        'features.agentEvaluation.suites.hintStop',
        'Stop the run: the run ends as errored when a run limit is reached, and the cases scored so far stay. The check runs between model calls, so a run can pass the limit by the call that crosses it.',
      );
}

export function limitHints(form: SuiteForm): LimitHints {
  return { costs: costHint(form), perCase: perCaseHint(form), whenReached: whenReachedHint(form) };
}
