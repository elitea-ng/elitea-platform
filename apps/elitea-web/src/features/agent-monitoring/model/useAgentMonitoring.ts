/**
 * The project's monitoring overview and the writes behind it. Every write
 * invalidates the overview: a consent decision changes what the list may
 * show, and a watch change changes the cap in force.
 */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { getGetAgentMonitoringQueryKey } from '@/shared/api/generated/applications/applications';
import type {
  MonitoringAgent,
  MonitoringAgentRequest,
  MonitoringConsentResult,
  MonitoringOverview,
  MonitoringRunStarted,
} from '@/shared/api/generated/model';

import { decideConsent, fetchOverview, runNow, unwatchAgent, watchAgent } from '../api/agentMonitoringApi';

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

export function useMonitoringActions(projectId: string) {
  const client = useQueryClient();
  const invalidate = (): Promise<void> => client.invalidateQueries({ queryKey: getGetAgentMonitoringQueryKey(projectId) });
  const watch = useMutation<MonitoringAgent, Error, { readonly applicationId: number; readonly body: MonitoringAgentRequest }>({
    mutationFn: ({ applicationId, body }) => watchAgent(projectId, applicationId, body),
    onSuccess: invalidate,
  });
  const unwatch = useMutation<void, Error, number>({
    mutationFn: (applicationId) => unwatchAgent(projectId, applicationId),
    onSuccess: invalidate,
  });
  const consent = useMutation<MonitoringConsentResult, Error, boolean>({
    mutationFn: (granted) => decideConsent(projectId, granted),
    onSuccess: invalidate,
  });
  const run = useMutation<MonitoringRunStarted, Error, number>({
    mutationFn: (applicationId) => runNow(projectId, applicationId),
    onSuccess: invalidate,
  });
  return { watch, unwatch, consent, run };
}
