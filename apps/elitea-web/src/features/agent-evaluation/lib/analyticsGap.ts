/** Why a run has no usage figures to show, as a state and in words. */
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { AnalyticsEvaluationRun } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

export type AnalyticsGap = 'forbidden' | 'unavailable';

export function gapOf(error: unknown): AnalyticsGap | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return undefined;
  if (error.failure.status === 403) return 'forbidden';
  return error.failure.status === 501 || error.failure.status === 404 ? 'unavailable' : undefined;
}

export function gapText(analytics: AnalyticsEvaluationRun | undefined, gap: AnalyticsGap | undefined): string | undefined {
  if (gap === 'forbidden') {
    return t('features.agentEvaluation.insights.forbidden', 'Consumption figures need the analytics permission.');
  }
  if (gap === 'unavailable') {
    return t('features.agentEvaluation.insights.unavailable', 'This deployment does not record consumption.');
  }
  if (analytics?.available === false) {
    return analytics.unavailable_reason === 'log_pruned'
      ? t('features.agentEvaluation.insights.pruned', 'The gateway no longer holds this run’s calls.')
      : t('features.agentEvaluation.insights.beforeAttribution', 'This run started before consumption was recorded.');
  }
  return undefined;
}
