/**
 * Project monitoring of agents (ADR-0040 Amendment 1, issue 4129), over the
 * generated fetchers. Each call unwraps the transport envelope once, so no
 * caller reads a field of the envelope as if it were the answer.
 */
import {
  deleteMonitoredAgent,
  getAgentMonitoring,
  getMonitoringNotice,
  getMonitoringRun,
  getMonitoringTurn,
  putMonitoredAgent,
  putMonitoringConsent,
  runMonitoredAgentNow,
} from '@/shared/api/generated/applications/applications';
import type {
  MonitoringAgent,
  MonitoringAgentRequest,
  MonitoringConsentResult,
  MonitoringNotice,
  MonitoringOverview,
  MonitoringRunFigures,
  MonitoringRunStarted,
  MonitoringTurnReading,
} from '@/shared/api/generated/model';
import { wireId, type AgentId } from '@elitea/client-core/ids';

function bodyOf<T>(envelope: unknown): T {
  return (envelope as { readonly data: T }).data;
}

/* manifest: agentMonitoring.overview */
export async function fetchOverview(projectId: string): Promise<MonitoringOverview> {
  return bodyOf<MonitoringOverview>(await getAgentMonitoring(projectId));
}

/* manifest: agentMonitoring.notice */
export async function fetchNotice(projectId: string): Promise<MonitoringNotice> {
  return bodyOf<MonitoringNotice>(await getMonitoringNotice(projectId));
}

/* manifest: agentMonitoring.watch */
export async function watchAgent(projectId: string, applicationId: AgentId, body: MonitoringAgentRequest): Promise<MonitoringAgent> {
  return bodyOf<MonitoringAgent>(await putMonitoredAgent(projectId, wireId(applicationId), body));
}

/* manifest: agentMonitoring.unwatch */
export async function unwatchAgent(projectId: string, applicationId: AgentId): Promise<void> {
  await deleteMonitoredAgent(projectId, wireId(applicationId));
}

/* manifest: agentMonitoring.consent */
export async function decideConsent(projectId: string, granted: boolean): Promise<MonitoringConsentResult> {
  return bodyOf<MonitoringConsentResult>(await putMonitoringConsent(projectId, { granted }));
}

/* manifest: agentMonitoring.runNow */
export async function runNow(projectId: string, applicationId: AgentId): Promise<MonitoringRunStarted> {
  return bodyOf<MonitoringRunStarted>(await runMonitoredAgentNow(projectId, wireId(applicationId)));
}

/* manifest: agentMonitoring.run */
export async function fetchRun(projectId: string, applicationId: AgentId, runId: number): Promise<MonitoringRunFigures> {
  return bodyOf<MonitoringRunFigures>(await getMonitoringRun(projectId, wireId(applicationId), runId));
}

/* manifest: agentMonitoring.turn */
export async function fetchTurn(projectId: string, applicationId: AgentId, runId: number, turnId: number): Promise<MonitoringTurnReading> {
  return bodyOf<MonitoringTurnReading>(await getMonitoringTurn(projectId, wireId(applicationId), runId, turnId));
}
