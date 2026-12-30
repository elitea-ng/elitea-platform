import { useQuery } from '@tanstack/react-query';

import { fetchForkDocument, type EntityExportDocument } from '../api/lifecycleApi';
import type { EntityId, VersionId } from '@elitea/client-core/ids';

/**
 * The fork document of the entity, read each time the Fork dialog opens. It
 * shows what the fork carries, and the fork sends the same document. It is
 * never served from the cache, so the notes and the lists are the saved ones
 * (#4956).
 */
export function useForkDocument(
  projectId: string | undefined,
  entityId: EntityId | undefined,
  versionId: VersionId | undefined,
  open: boolean,
): { readonly document: EntityExportDocument | undefined; readonly isLoading: boolean; readonly isError: boolean } {
  const query = useQuery({
    queryKey: ['agent-lifecycle', 'fork-document', projectId, entityId, versionId],
    queryFn: () => fetchForkDocument(projectId ?? '', entityId as EntityId, versionId),
    enabled: open && projectId !== undefined && entityId !== undefined,
    staleTime: 0,
    gcTime: 0,
  });
  return { document: query.data, isLoading: query.isLoading, isError: query.isError };
}
