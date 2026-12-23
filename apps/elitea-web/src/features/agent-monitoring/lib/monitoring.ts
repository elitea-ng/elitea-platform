/**
 * Labels and the server's refusal for the monitoring page. Every code of the
 * closed lists has its own sentence; a code this build does not know is shown
 * as the generic one, never as the raw code.
 */
import type { MonitoringAgent, MonitoringRunStarted } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

export type MonitoringMode = MonitoringAgent['mode'];
export type MonitoringStatus = MonitoringAgent['status'];

export const MONITORING_MODES: readonly MonitoringMode[] = ['live', 'history', 'hybrid'];

export function modeLabel(mode: MonitoringMode): string {
  switch (mode) {
    case 'live':
      return t('features.agentMonitoring.mode.live', 'Live');
    case 'history':
      return t('features.agentMonitoring.mode.history', 'History');
    case 'hybrid':
      return t('features.agentMonitoring.mode.hybrid', 'Hybrid');
  }
}

export function statusLabel(status: MonitoringStatus): string {
  switch (status) {
    case 'passed':
      return t('features.agentMonitoring.status.passed', 'Passed');
    case 'warning':
      return t('features.agentMonitoring.status.warning', 'Warning');
    case 'failed':
      return t('features.agentMonitoring.status.failed', 'Failed');
    case 'not_evaluated':
      return t('features.agentMonitoring.status.notEvaluated', 'Not evaluated');
  }
}

/** Why an agent was not evaluated, for the codes of the closed list. */
export function reasonLabel(reason: string | undefined): string {
  switch (reason) {
    case 'consent_missing':
      return t('features.agentMonitoring.reason.consentMissing', 'The project has not agreed to evaluate chat history.');
    case 'platform_disabled':
      return t('features.agentMonitoring.reason.platformDisabled', 'Monitoring of chat history is off on this platform.');
    case 'history_too_thin':
      return t('features.agentMonitoring.reason.historyTooThin', 'Not enough chat turns to judge yet.');
    case 'daily_cap':
      return t('features.agentMonitoring.reason.dailyCap', 'The daily limit of judged turns was reached.');
    case 'no_live_source':
      return t('features.agentMonitoring.reason.noLiveSource', 'There is no live source to judge yet.');
    case 'actor_lost_access':
      return t('features.agentMonitoring.reason.actorLostAccess', 'The person who set this up no longer has access.');
    case 'never_run':
      return t('features.agentMonitoring.reason.neverRun', 'Not evaluated yet.');
    case undefined:
    default:
      return t('features.agentMonitoring.reason.unknown', 'Not evaluated.');
  }
}

/** The server's answer to a refused or failed write, as a sentence. */
export function monitoringError(error: unknown): string {
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const body = error.failure.body;
    const code = typeof body === 'object' && body !== null ? (body as Record<string, unknown>)['code'] : undefined;
    if (code === 'monitoring.cap_reached') {
      return t('features.agentMonitoring.error.capReached', 'The project already watches the most agents it can.');
    }
    if (code === 'monitoring.disabled_by_platform') {
      return t('features.agentMonitoring.error.disabledByPlatform', 'Monitoring of chat history is off on this platform.');
    }
    if (code === 'monitoring.run_in_progress') {
      return t('features.agentMonitoring.error.runInProgress', 'This agent already has a run in progress.');
    }
    if (code === 'monitoring.consent_missing') return reasonLabel('consent_missing');
    if (code === 'monitoring.platform_disabled') return reasonLabel('platform_disabled');
    if (code === 'monitoring.session_required') {
      return t('features.agentMonitoring.error.sessionRequired', 'Sign in to the web app to change this.');
    }
    if (error.failure.status === 403) {
      return t('features.agentMonitoring.error.forbidden', 'You do not have permission to change this.');
    }
  }
  return t('features.agentMonitoring.error.generic', 'That did not go through.');
}

/** What a started run says: it began, or why nothing was judged. */
export function runStartedMessage(name: string, result: MonitoringRunStarted): string {
  if (result.not_evaluated !== undefined && result.not_evaluated !== '') {
    return t('features.agentMonitoring.run.notEvaluated', 'Nothing was judged for {{name}}: {{reason}}', {
      name,
      reason: reasonLabel(result.not_evaluated),
    });
  }
  return t('features.agentMonitoring.run.started', 'The run for {{name}} was accepted. The row shows how it ends.', { name });
}
