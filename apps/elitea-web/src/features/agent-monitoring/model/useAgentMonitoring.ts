/**
 * The project's monitoring overview and the writes behind it. Every write
 * invalidates the overview: a consent decision changes what the list may
 * show, and a watch change changes the cap in force.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { getGetAgentMonitoringQueryKey, getGetMonitoringNoticeQueryKey, getGetMonitoringRunQueryKey, getGetMonitoringTurnQueryKey } from '@/shared/api/generated/applications/applications';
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

import { decideConsent, fetchNotice, fetchOverview, fetchRun, fetchTurn, runNow, unwatchAgent, watchAgent } from '../api/agentMonitoringApi';
import { wireId, type AgentId } from '@elitea/client-core/ids';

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
export function useMonitoringRun(projectId: string, applicationId: AgentId, runId: number) {
  return useQuery<MonitoringRunFigures>({
    queryKey: getGetMonitoringRunQueryKey(projectId, wireId(applicationId), runId),
    queryFn: () => fetchRun(projectId, applicationId, runId),
    retry: false,
  });
}

/**
 * The masked reading of one turn. Not kept after it is closed: an agreement
 * that is withdrawn stops the next opening, and a cached copy would not.
 */
export function useMonitoringTurn(projectId: string, applicationId: AgentId, runId: number, turnId: number) {
  return useQuery<MonitoringTurnReading>({
    queryKey: getGetMonitoringTurnQueryKey(projectId, wireId(applicationId), runId, turnId),
    queryFn: () => fetchTurn(projectId, applicationId, runId, turnId),
    retry: false,
    gcTime: 0,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
}

export function useMonitoringActions(projectId: string) {
  const client = useQueryClient();
  const invalidate = (): Promise<void> => client.invalidateQueries({ queryKey: getGetAgentMonitoringQueryKey(projectId) });
  const watch = useMutation<MonitoringAgent, Error, { readonly applicationId: AgentId; readonly body: MonitoringAgentRequest }>({
    mutationFn: ({ applicationId, body }) => watchAgent(projectId, applicationId, body),
    onSuccess: invalidate,
  });
  const unwatch = useMutation<void, Error, number>({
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
  const run = useMutation<MonitoringRunStarted, Error, number>({
    mutationFn: (applicationId) => runNow(projectId, applicationId),
    onSuccess: invalidate,
  });
  return { watch, unwatch, consent, run };
}
