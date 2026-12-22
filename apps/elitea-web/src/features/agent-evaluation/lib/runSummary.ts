/**
 * The verdict of a run in words (issue 4145).
 *
 * THE SERVER DECIDES. `run.summary` carries the verdict, its reasons and the
 * case counts, computed in one place for the run row, the scorecard and the
 * export. This module only turns the registered codes into text. A run without
 * a summary (a server from before client contract 1.143) has no verdict to
 * show, and a code this build does not know is not read as a pass.
 */
import type { EvalRun, EvalRunSummary } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import type { StatusTone } from '@/shared/ui/status-chip';

export interface VerdictText {
  readonly label: string;
  readonly tone: StatusTone;
  /** The reasons, the most important first, in one sentence each. */
  readonly reasons: readonly string[];
}

function labelOf(verdict: string): { readonly label: string; readonly tone: StatusTone } {
  switch (verdict) {
    case 'evaluation.verdict_passed':
      return { label: t('features.agentEvaluation.verdict.passed', 'Passed'), tone: 'success' };
    case 'evaluation.verdict_warning':
      return { label: t('features.agentEvaluation.verdict.warning', 'Warning'), tone: 'warning' };
    case 'evaluation.verdict_failed':
      return { label: t('features.agentEvaluation.verdict.failed', 'Failed'), tone: 'danger' };
    default:
      return { label: t('features.agentEvaluation.verdict.none', 'No verdict'), tone: 'neutral' };
  }
}

function reasonText(reason: string, summary: EvalRunSummary): string | undefined {
  switch (reason) {
    case 'evaluation.verdict_reason_score_low':
      return t('features.agentEvaluation.verdict.scoreLow', 'The score is below 50');
    case 'evaluation.verdict_reason_targets_missed':
      return t('features.agentEvaluation.verdict.targetsMissed', '{{missed}} of {{targets}} target(s) missed', {
        missed: summary.targets_missed,
        targets: summary.targets,
      });
    case 'evaluation.verdict_reason_cases_errored':
      return t('features.agentEvaluation.verdict.casesErrored', 'Some results ended with an error');
    case 'evaluation.verdict_reason_cases_unscored':
      return t('features.agentEvaluation.verdict.casesUnscored', 'Some results have no score');
    case 'evaluation.verdict_reason_limit_reached':
      return t('features.agentEvaluation.verdict.limitReached', 'The run reached its limit before every case was scored');
    case 'evaluation.verdict_reason_run_failed':
      return t('features.agentEvaluation.verdict.runFailed', 'The run ended with an error');
    case 'evaluation.verdict_reason_run_stopped':
      return t('features.agentEvaluation.verdict.runStopped', 'The run was stopped');
    case 'evaluation.verdict_reason_no_targets':
      return t('features.agentEvaluation.verdict.noTargets', 'No dimension has a target');
    case 'evaluation.verdict_reason_no_score':
      return t('features.agentEvaluation.verdict.noScore', 'Nothing was scored');
    case 'evaluation.verdict_reason_not_finished':
      return t('features.agentEvaluation.verdict.notFinished', 'The run has not finished');
    default:
      return undefined;
  }
}

/** The verdict in words; `undefined` when the server sent none. */
export function verdictText(run: EvalRun): VerdictText | undefined {
  const { summary } = run;
  if (summary === undefined) return undefined;
  const reasons = summary.reasons.flatMap((reason) => reasonText(reason, summary) ?? []);
  return { ...labelOf(summary.verdict), reasons };
}

export interface CountRow {
  readonly key: string;
  readonly label: string;
  readonly value: number;
}

/**
 * The counts of a run. The four of the results page are always there; the two
 * groups that explain a sum that does not add up appear when they hold a case.
 */
export function summaryCounts(summary: EvalRunSummary): readonly CountRow[] {
  const rows: CountRow[] = [
    { key: 'cases', label: t('features.agentEvaluation.verdict.countCases', 'Cases'), value: summary.cases },
    { key: 'met', label: t('features.agentEvaluation.verdict.countMet', 'Met all targets'), value: summary.met_all_targets },
    { key: 'missed', label: t('features.agentEvaluation.verdict.countMissed', 'Missed'), value: summary.missed },
    { key: 'errors', label: t('features.agentEvaluation.verdict.countErrors', 'Errors'), value: summary.errors },
  ];
  if (summary.unscored > 0) {
    rows.push({ key: 'unscored', label: t('features.agentEvaluation.verdict.countUnscored', 'Not scored'), value: summary.unscored });
  }
  if (summary.no_targets > 0) {
    rows.push({ key: 'no-targets', label: t('features.agentEvaluation.verdict.countNoTargets', 'Without a target'), value: summary.no_targets });
  }
  return rows;
}
