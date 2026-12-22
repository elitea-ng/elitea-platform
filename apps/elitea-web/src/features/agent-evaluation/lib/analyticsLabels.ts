/** The names on the rows of a run's usage tables. A row that names nobody still counts, so it says so. */
import type { AnalyticsRunModel, AnalyticsRunUser } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

export function userLabel(row: Pick<AnalyticsRunUser, 'user_id' | 'email' | 'name'>): string {
  const label = [row.name, row.email].find((value) => value !== undefined && value !== '');
  if (label !== undefined) return label;
  return row.user_id === ''
    ? t('features.agentEvaluation.analytics.noUser', 'No user recorded')
    : t('features.agentEvaluation.analytics.userNumber', 'User {{id}}', { id: row.user_id });
}

export function modelLabel(row: Pick<AnalyticsRunModel, 'provider' | 'model'>): string {
  if (row.model === '') return t('features.agentEvaluation.analytics.noModel', 'No model resolved');
  // The same model name can come from two providers.
  return row.provider === '' ? row.model : `${row.provider} / ${row.model}`;
}

/** An event type this build does not know is shown as it is. */
export function eventLabel(eventType: string): string {
  switch (eventType) {
    case 'agent_model_call':
      return t('features.agentEvaluation.analytics.eventAgent', 'Model call (agent)');
    case 'judge_model_call':
      return t('features.agentEvaluation.analytics.eventJudge', 'Model call (judge)');
    case 'tool_call':
      return t('features.agentEvaluation.analytics.eventTool', 'Tool call');
    case 'retrieval':
      return t('features.agentEvaluation.analytics.eventRetrieval', 'Retrieval');
    case 'delegation':
      return t('features.agentEvaluation.analytics.eventDelegation', 'Delegation to another agent');
    default:
      return eventType;
  }
}
