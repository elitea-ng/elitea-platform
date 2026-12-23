/**
 * Project monitoring of agents (ADR-0040 Amendment 1, issue 4129), over the
 * generated fetchers. Each call unwraps the transport envelope once, so no
 * caller reads a field of the envelope as if it were the answer.
 */
import {
  deleteMonitoredAgent,
  getAgentMonitoring,
  putMonitoredAgent,
  putMonitoringConsent,
  runMonitoredAgentNow,
} from '@/shared/api/generated/applications/applications';
import type {
  MonitoringAgent,
  MonitoringAgentRequest,
  MonitoringConsentResult,
  MonitoringOverview,
  MonitoringRunStarted,
} from '@/shared/api/generated/model';

function bodyOf<T>(envelope: unknown): T {
  return (envelope as { readonly data: T }).data;
}

/* manifest: agentMonitoring.overview */
export async function fetchOverview(projectId: string): Promise<MonitoringOverview> {
  return bodyOf<MonitoringOverview>(await getAgentMonitoring(projectId));
}

/* manifest: agentMonitoring.watch */
export async function watchAgent(projectId: string, applicationId: number, body: MonitoringAgentRequest): Promise<MonitoringAgent> {
  return bodyOf<MonitoringAgent>(await putMonitoredAgent(projectId, applicationId, body));
}

/* manifest: agentMonitoring.unwatch */
export async function unwatchAgent(projectId: string, applicationId: number): Promise<void> {
  await deleteMonitoredAgent(projectId, applicationId);
}

/* manifest: agentMonitoring.consent */
export async function decideConsent(projectId: string, granted: boolean): Promise<MonitoringConsentResult> {
  return bodyOf<MonitoringConsentResult>(await putMonitoringConsent(projectId, { granted }));
}

/* manifest: agentMonitoring.runNow */
export async function runNow(projectId: string, applicationId: number): Promise<MonitoringRunStarted> {
  return bodyOf<MonitoringRunStarted>(await runMonitoredAgentNow(projectId, applicationId));
}
