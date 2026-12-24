import { useQuery } from '@tanstack/react-query';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { queryKeys } from '@/api/queries/keys';
import type { ObjectId } from '@/api/ids';

/**
 * Whether the project agreed that agent answers may be scored from chat history
 * (`getMonitoringNotice`, client contract 1.149). The answer is one boolean. A
 * failed read, or a server without the route, shows no notice.
 */
export async function fetchMonitoringNotice(projectId: ObjectId, client: ApiClient = sessionApiClient()): Promise<boolean> {
  const { data, response } = await client.GET('/projects/{project_id}/agent_monitoring/notice', {
    params: { path: { project_id: String(projectId) } },
  });
  if (!response.ok) throw new Error(`monitoring notice: ${response.status}`);
  return data?.chat_history_scored === true;
}

export function useMonitoringNotice(projectId: ObjectId | null): boolean {
  const query = useQuery({
    queryKey: queryKeys.monitoringNotice(projectId ?? 0),
    queryFn: () => fetchMonitoringNotice(projectId!),
    enabled: projectId !== null,
    staleTime: 60_000,
    retry: false,
  });
  return query.data === true;
}
