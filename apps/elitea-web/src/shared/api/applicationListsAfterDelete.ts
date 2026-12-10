import type { QueryClient } from '@tanstack/react-query';

import { getListApplicationsQueryKey } from './generated/applications/applications';

/**
 * Issue 3394: after an agent or pipeline is deleted, its project's list pages
 * must not show it again. A list nobody is watching is dropped, so the list page
 * mounts on a fresh read instead of painting the cached rows (the deleted one
 * among them) before its refetch lands. A list on screen is refetched in place.
 * Awaited by the callers before they navigate. A failed refetch is not the
 * delete's failure, so it is swallowed here.
 */
export async function refreshApplicationListsAfterDelete(queryClient: QueryClient, projectId: string): Promise<void> {
  const queryKey = getListApplicationsQueryKey(projectId);
  queryClient.removeQueries({ queryKey, type: 'inactive' });
  await queryClient.invalidateQueries({ queryKey }).catch(() => undefined);
}
