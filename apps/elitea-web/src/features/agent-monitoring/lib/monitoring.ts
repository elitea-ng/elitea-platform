/**
 * Labels and the server's refusal for the monitoring page. Every code of the
 * closed lists has its own sentence; a code this build does not know is shown
 * as the generic one, never as the raw code.
 */
import type { MonitoringAgent } from '@/shared/api/generated/model';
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
      return t('features.agentMonitoring.reason.actorLostAccess', 'No one who set this up can open this agent any more, so it was not checked.');
    case 'never_run':
      return t('features.agentMonitoring.reason.neverRun', 'Not evaluated yet.');
    case undefined:
    default:
      return t('features.agentMonitoring.reason.unknown', 'Not evaluated.');
  }
}

/** The sentence of each refusal code the monitoring routes answer with. */
const REFUSALS: Readonly<Record<string, () => string>> = {
  'monitoring.cap_reached': () => t('features.agentMonitoring.error.capReached', 'The project already watches the most agents it can.'),
  'monitoring.disabled_by_platform': () => t('features.agentMonitoring.error.disabledByPlatform', 'Monitoring of chat history is off on this platform.'),
  'monitoring.run_in_progress': () => t('features.agentMonitoring.error.runInProgress', 'This agent already has a run in progress.'),
  'monitoring.run_too_soon': () =>
    t('features.agentMonitoring.error.runTooSoon', 'This agent was run less than five minutes ago. Try again in a few minutes.'),
  'monitoring.consent_missing': () => reasonLabel('consent_missing'),
  'monitoring.platform_disabled': () => reasonLabel('platform_disabled'),
  'monitoring.analysis_no_run': () =>
    t('features.agentMonitoring.error.analysisNoRun', 'There is no recent run on chat history to analyse. Run the agent first, then try again.'),
  'monitoring.analysis_cap_reached': () =>
    t('features.agentMonitoring.error.analysisCapReached', 'The project has used its analyses for today. Try again tomorrow.'),
  'monitoring.analysis_budget_exhausted': () =>
    t('features.agentMonitoring.error.analysisBudget', 'The budget of the project is used up, so the model was not called.'),
  'monitoring.analysis_failed': () =>
    t('features.agentMonitoring.error.analysisFailed', 'The model gave no answer that could be used. Try again in a moment.'),
  'monitoring.analysis_run_not_latest': () =>
    t('features.agentMonitoring.error.analysisNotLatest', 'Only the newest run on chat history can be analysed. Open that run instead.'),
  'monitoring.analysis_version_changed': () =>
    t('features.agentMonitoring.error.analysisVersionChanged', 'The instructions changed after this run, so its notes no longer fit them. Run the agent again, then analyse.'),
  'monitoring.analysis_version_gone': () =>
    t('features.agentMonitoring.error.analysisVersionGone', 'The version this run judged was deleted, so it cannot be analysed.'),
  'monitoring.analysis_attempts_exhausted': () =>
    t('features.agentMonitoring.error.analysisAttempts', 'Too many analyses failed today, so no more are tried until tomorrow.'),
  'monitoring.analysis_version_forbidden': () =>
    t('features.agentMonitoring.error.analysisVersionForbidden', 'You need permission to read agent versions to analyse an agent.'),
  'monitoring.session_required': () => t('features.agentMonitoring.error.sessionRequired', 'Sign in to the web app to change this.'),
};

/** The server's answer to a refused or failed write, as a sentence. */
export function monitoringError(error: unknown): string {
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const body = error.failure.body;
    const code = typeof body === 'object' && body !== null ? (body as Record<string, unknown>)['code'] : undefined;
    const sentence = typeof code === 'string' ? REFUSALS[code] : undefined;
    if (sentence !== undefined) return sentence();
    if (error.failure.status === 403) {
      return t('features.agentMonitoring.error.forbidden', 'You do not have permission to change this.');
    }
  }
  return t('features.agentMonitoring.error.generic', 'That did not go through.');
}

/** What an accepted run says: the row follows it. */
export function runStartedMessage(name: string): string {
  return t('features.agentMonitoring.run.started', 'The run for {{name}} was accepted. The row shows how it ends.', { name });
}
