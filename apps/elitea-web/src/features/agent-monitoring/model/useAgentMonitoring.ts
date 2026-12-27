/**
 * The project's monitoring overview and the writes behind it. Every write
 * invalidates the overview: a consent decision changes what the list may
 * show, and a watch change changes the cap in force.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { getGetAgentMonitoringQueryKey, getGetMonitoringNoticeQueryKey, getGetMonitoringRunQueryKey, getGetMonitoringTurnQueryKey } from '@/shared/api/generated/applications/applications';
import type {
  ApplicationVersionDetail,
  MonitoringAgent,
  MonitoringAnalysis,
  MonitoringAgentRequest,
  MonitoringConsentResult,
  MonitoringNotice,
  MonitoringOverview,
  MonitoringRunFigures,
  MonitoringRunStarted,
  MonitoringTurnReading,
} from '@/shared/api/generated/model';

import {
  analyzeAgent,
  decideConsent,
  fetchNotice,
  fetchOverview,
  fetchRun,
  fetchTurn,
  runNow,
  fetchVersionState,
  saveInstructionDraft,
  unwatchAgent,
  watchAgent,
} from '../api/agentMonitoringApi';
import { type AgentId, type VersionId } from '@elitea/client-core/ids';

/**
 * The overview, read again every few seconds while a run is going (or just
 * accepted), so the row shows how it ends without a reload.
 */
export function useMonitoringOverview(projectId: string, enabled = true, follow = false) {
  return useQuery<MonitoringOverview>({
    queryKey: getGetAgentMonitoringQueryKey(projectId),
    queryFn: () => fetchOverview(projectId),
    enabled: enabled && projectId !== '',
    retry: false,
    refetchInterval: (query) => (follow || query.state.data?.agents.some((agent) => agent.last_run_status === 'running') ? FOLLOW_MS : false),
  });
}

const FOLLOW_MS = 3000;

/** Whether the chat must say that answers may be scored. A read that fails shows nothing. */
export function useMonitoringNotice(projectId: string | undefined) {
  return useQuery<MonitoringNotice>({
    queryKey: getGetMonitoringNoticeQueryKey(projectId ?? ''),
    queryFn: () => fetchNotice(projectId ?? ''),
    enabled: projectId !== undefined && projectId !== '',
    retry: false,
    staleTime: 60_000,
  });
}

/** One run as figures. */
export function useMonitoringRun(projectId: string, applicationId: AgentId, runId: string) {
  return useQuery<MonitoringRunFigures>({
    queryKey: getGetMonitoringRunQueryKey(projectId, applicationId, runId),
    queryFn: () => fetchRun(projectId, applicationId, runId),
    retry: false,
  });
}

/**
 * The masked reading of one turn. Not kept after it is closed: an agreement
 * that is withdrawn stops the next opening, and a cached copy would not.
 */
export function useMonitoringTurn(projectId: string, applicationId: AgentId, runId: string, turnId: string) {
  return useQuery<MonitoringTurnReading>({
    queryKey: getGetMonitoringTurnQueryKey(projectId, applicationId, runId, turnId),
    queryFn: () => fetchTurn(projectId, applicationId, runId, turnId),
    retry: false,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
}

/**
 * Analyze with AI on one run, which the server requires to be the agent's newest on chat history. A person starts it; nothing
 * is kept in the cache, because the analysis holds words of the judge's notes.
 */
export function useMonitoringAnalysis(projectId: string, applicationId: AgentId) {
  return useMutation<MonitoringAnalysis, Error, string>({
    mutationFn: (runId) => analyzeAgent(projectId, applicationId, runId),
    gcTime: 0,
  });
}

interface DraftArgs {
  readonly versionId: VersionId;
  readonly instructions: string;
  readonly name: string;
  readonly inPlace: boolean;
  /** The instructions the analysis was made on. */
  readonly analysed: string;
}

/** The answering version's name and status, to say whether it can be rewritten in place. */
export function useVersionState(projectId: string, applicationId: AgentId, versionId: VersionId | null) {
  return useQuery({
    queryKey: ['monitoringVersionState', projectId, applicationId, versionId],
    queryFn: () => fetchVersionState(projectId, applicationId, versionId as VersionId),
    enabled: versionId !== null,
    retry: false,
  });
}

/** Saves the proposal as a draft version; only the person's click calls it. */
export function useSaveInstructionDraft(projectId: string, applicationId: AgentId) {
  return useMutation<ApplicationVersionDetail, Error, DraftArgs>({
    mutationFn: ({ versionId, instructions, name, inPlace, analysed }) =>
      saveInstructionDraft(projectId, applicationId, versionId, instructions, name, inPlace, analysed),
  });
}

export function useMonitoringActions(projectId: string) {
  const client = useQueryClient();
  const invalidate = (): Promise<void> => client.invalidateQueries({ queryKey: getGetAgentMonitoringQueryKey(projectId) });
  const watch = useMutation<MonitoringAgent, Error, { readonly applicationId: AgentId; readonly body: MonitoringAgentRequest }>({
    mutationFn: ({ applicationId, body }) => watchAgent(projectId, applicationId, body),
    onSuccess: invalidate,
  });
  const unwatch = useMutation<void, Error, string>({
    mutationFn: (applicationId) => unwatchAgent(projectId, applicationId),
    onSuccess: invalidate,
  });
  const consent = useMutation<MonitoringConsentResult, Error, boolean>({
    mutationFn: (granted) => decideConsent(projectId, granted),
    // The chat says whether answers may be scored: that answer just changed.
    onSuccess: async () => {
      await Promise.all([
        invalidate(),
        client.invalidateQueries({ queryKey: getGetMonitoringNoticeQueryKey(projectId) }),
      ]);
    },
  });
  const run = useMutation<MonitoringRunStarted, Error, string>({
    mutationFn: (applicationId) => runNow(projectId, applicationId),
    onSuccess: invalidate,
  });
  return { watch, unwatch, consent, run };
}
