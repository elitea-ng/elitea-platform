import { useQuery } from '@tanstack/react-query';

import { fetchForkDocument, type EntityExportDocument } from '../api/lifecycleApi';
import { fetchSkillForkDocument, fetchToolkitForkDocument } from '../api/standaloneForkApi';
import type { ForkKind } from '../lib/forkKind';
import type { EntityId, VersionId } from '@elitea/client-core/ids';

export interface ForkDocumentState {
  readonly document: EntityExportDocument | undefined;
  /** The document of THIS opening is being read. */
  readonly isLoading: boolean;
  readonly isError: boolean;
  readonly retry: () => void;
}

/** Reads the fork document of one entity, by what the entity is. */
function readForkDocument(kind: ForkKind, projectId: string, entityId: EntityId, versionId: VersionId | undefined): Promise<EntityExportDocument> {
  if (kind === 'skill') return fetchSkillForkDocument(projectId, entityId, versionId);
  if (kind === 'toolkit') return fetchToolkitForkDocument(projectId, entityId);
  return fetchForkDocument(projectId, entityId, versionId);
}

/**
 * The fork document of the entity, read once for each opening of the Fork
 * dialog. It shows what the fork carries, and the fork sends the same
 * document, so the choice of the user and the document stay together.
 *
 * `session` counts the openings and is part of the query key. The component
 * that holds this hook stays mounted between openings, so without it the data
 * of the first opening would show again, and be sent, while the second read
 * runs (#4956). A background read (focus, reconnect) is off: a new read can
 * carry new `import_uuid` values, and the ticks of the user would then match
 * nothing.
 */
export function useForkDocument(
  kind: ForkKind,
  projectId: string | undefined,
  entityId: EntityId | undefined,
  versionId: VersionId | undefined,
  open: boolean,
  session: number,
): ForkDocumentState {
  const query = useQuery({
    queryKey: ['agent-lifecycle', 'fork-document', kind, projectId, entityId, versionId, session],
    queryFn: () => readForkDocument(kind, projectId ?? '', entityId as EntityId, versionId),
    enabled: open && projectId !== undefined && entityId !== undefined,
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchOnMount: false,
  });
  return {
    document: open ? query.data : undefined,
    isLoading: open && query.isPending && !query.isError,
    isError: open && query.isError,
    retry: () => void query.refetch(),
  };
}
