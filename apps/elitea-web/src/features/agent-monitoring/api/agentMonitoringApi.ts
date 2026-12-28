/**
 * Project monitoring of agents (ADR-0040 Amendment 1, issue 4129), over the
 * generated fetchers. Each call unwraps the transport envelope once, so no
 * caller reads a field of the envelope as if it were the answer.
 */
import {
  analyzeMonitoredAgent,
  deleteMonitoredAgent,
  getApplicationVersionDetail,
  getAgentMonitoring,
  getMonitoringNotice,
  getMonitoringRun,
  getMonitoringTurn,
  putMonitoredAgent,
  putMonitoringConsent,
  runMonitoredAgentNow,
  saveApplicationNewVersion,
  updateApplicationVersion,
} from '@/shared/api/generated/applications/applications';
import type {
  ApplicationVersionDetail,
  MonitoringAgent,
  MonitoringAnalysis,
  SaveApplicationNewVersionBody,
  VersionWriteRequest,
  MonitoringAgentRequest,
  MonitoringConsentResult,
  MonitoringNotice,
  MonitoringOverview,
  MonitoringRunFigures,
  MonitoringRunStarted,
  MonitoringTurnReading,
} from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { draftVersionBody } from '@/shared/lib/versionDraft';
import { type AgentId, type VersionId } from '@elitea/client-core/ids';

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
  return bodyOf<MonitoringAgent>(await putMonitoredAgent(projectId, applicationId, body));
}

/* manifest: agentMonitoring.unwatch */
export async function unwatchAgent(projectId: string, applicationId: AgentId): Promise<void> {
  await deleteMonitoredAgent(projectId, applicationId);
}

/* manifest: agentMonitoring.consent */
export async function decideConsent(projectId: string, granted: boolean): Promise<MonitoringConsentResult> {
  return bodyOf<MonitoringConsentResult>(await putMonitoringConsent(projectId, { granted }));
}

/* manifest: agentMonitoring.runNow */
export async function runNow(projectId: string, applicationId: AgentId): Promise<MonitoringRunStarted> {
  return bodyOf<MonitoringRunStarted>(await runMonitoredAgentNow(projectId, applicationId));
}

/* manifest: agentMonitoring.run */
export async function fetchRun(projectId: string, applicationId: AgentId, runId: string): Promise<MonitoringRunFigures> {
  return bodyOf<MonitoringRunFigures>(await getMonitoringRun(projectId, applicationId, runId));
}

/* manifest: agentMonitoring.turn */
export async function fetchTurn(projectId: string, applicationId: AgentId, runId: string, turnId: string): Promise<MonitoringTurnReading> {
  return bodyOf<MonitoringTurnReading>(await getMonitoringTurn(projectId, applicationId, runId, turnId));
}

/* manifest: agentMonitoring.analyze */
export async function analyzeAgent(projectId: string, applicationId: AgentId, runId: string): Promise<MonitoringAnalysis> {
  // The server checks that the run is the agent's latest one on chat history.
  return bodyOf<MonitoringAnalysis>(await analyzeMonitoredAgent(projectId, applicationId, { run_id: runId }));
}

/**
 * The instructions changed after they were analysed: the save was not made.
 * `current` is the text now stored, shown so the person can decide.
 */
export class StaleInstructionsError extends Error {
  readonly current: string;
  constructor(current: string) {
    super('The instructions changed after they were analysed.');
    this.name = 'StaleInstructionsError';
    this.current = current;
  }
}

/** The hex SHA-256 of a text, as the server computes it over the stored instructions. */
async function instructionsDigest(text: string): Promise<string> {
  const bytes = new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(text)));
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('');
}

function isInstructionsConflict(error: unknown): boolean {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http' || error.failure.status !== 409) return false;
  const body = error.failure.body;
  return typeof body === 'object' && body !== null && (body as Record<string, unknown>)['error'] === 'version_instructions_changed';
}

/** What the analysis reads of the answering version: its name and status decide whether it can be rewritten in place. */
export interface VersionState {
  readonly name: string;
  readonly status: string;
}

export async function fetchVersionState(projectId: string, applicationId: AgentId, versionId: VersionId): Promise<VersionState> {
  const detail = bodyOf<ApplicationVersionDetail>(await getApplicationVersionDetail(projectId, applicationId, versionId));
  return { name: detail.name, status: detail.status };
}

/**
 * Saves the proposed instructions through the agent's own version routes (their
 * permissions, their limits): a new DRAFT version, or, when the person chose it
 * and the version is an unreleased draft, the same version rewritten. It
 * publishes nothing. The analysis calls this only from a person's click.
 */
export async function saveInstructionDraft(
  projectId: string,
  applicationId: AgentId,
  versionId: VersionId,
  instructions: string,
  name: string,
  inPlace: boolean,
  analysed: string,
): Promise<ApplicationVersionDetail> {
  const base = bodyOf<ApplicationVersionDetail>(await getApplicationVersionDetail(projectId, applicationId, versionId));
  // A newer edit is never overwritten and never dropped from the copy: the fix
  // was written for the text that was analysed. For the in-place save the SERVER
  // compares in the same write (the window is none); for a new draft the text is
  // compared right here, after the read the draft is built from, so the window is
  // the one request that creates the draft, and it overwrites nothing.
  if (!inPlace && (base.instructions ?? '') !== analysed) throw new StaleInstructionsError(base.instructions ?? '');
  if (inPlace) {
    // The server refuses a published or embedded version; its reason is shown as it is.
    try {
      const updated = await updateApplicationVersion(projectId, applicationId, versionId, {
        ...draftVersionBody(base, instructions),
        name: base.name,
        expected_instructions_sha256: await instructionsDigest(analysed),
      } satisfies VersionWriteRequest);
      return bodyOf<ApplicationVersionDetail>(updated);
    } catch (error) {
      if (!isInstructionsConflict(error)) throw error;
      const now = bodyOf<ApplicationVersionDetail>(await getApplicationVersionDetail(projectId, applicationId, versionId));
      throw new StaleInstructionsError(now.instructions ?? '');
    }
  }
  const created = await saveApplicationNewVersion(projectId, applicationId, {
    ...draftVersionBody(base, instructions),
    name,
    copy_skills_from_version_id: versionId,
    copy_tools_from_version_id: versionId,
  } satisfies SaveApplicationNewVersionBody);
  return bodyOf<ApplicationVersionDetail>(created);
}
