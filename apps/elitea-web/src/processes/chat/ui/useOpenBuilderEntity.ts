/**
 * Opens an agent or pipeline the builder made in a chat answer in the editor
 * beside the chat (#4106, #3936), the way a participant of the rail opens.
 *
 * The chip names an id and a name only; the editor opens on a participant that
 * carries the version it edits. The version is read from the stored agent (its
 * default version), through the same mutex a rail click goes through, so an
 * editor that is already open asks before it is replaced.
 *
 * It answers `false` when it cannot open anything (no project, an entity that
 * cannot be read, a skill, which has no editor beside the chat), and the chip
 * then follows its link to the editor page.
 */
import { useCallback } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import type { BuilderEntity, BuilderEntityOpener } from '@/features/chat-messages';
import type { Participant } from '@/entities/participant';
import { getApplication, getGetApplicationQueryKey } from '@/shared/api/generated/applications/applications';
import { wireId } from '@elitea/client-core/ids';

/** The fields of the stored agent this opener reads. */
interface StoredApplication {
  readonly name?: string;
  readonly version_details?: { readonly id?: string };
  readonly versions?: readonly { readonly id?: string }[];
}

export interface UseOpenBuilderEntityParams {
  readonly projectId: string | undefined;
  readonly onShowAgentEditor: (participant: Participant) => void;
  readonly onShowPipelineEditor: (participant: Participant) => void;
}

/** The participant the editor opens on, or `undefined` when the stored agent has no version to edit. */
function participantOf(entity: BuilderEntity, projectId: string, stored: StoredApplication | undefined): Participant | undefined {
  const versionId = stored?.version_details?.id ?? stored?.versions?.[0]?.id;
  if (versionId === undefined) return undefined;
  const id = String(entity.id);
  const name = stored?.name ?? entity.name;
  return {
    id,
    entityName: entity.type === 'pipeline' ? 'pipeline' : 'application',
    entityMeta: { id, projectId, name },
    entitySettings: { versionId },
    meta: { id, name },
  };
}

export function useOpenBuilderEntity({ projectId, onShowAgentEditor, onShowPipelineEditor }: UseOpenBuilderEntityParams): BuilderEntityOpener {
  const queryClient = useQueryClient();
  return useCallback(
    async (entity) => {
      if (projectId === undefined || entity.type === 'skill') return false;
      // Fresh, not cached: the builder may have just written this version.
      const response = await queryClient.query({
        queryKey: getGetApplicationQueryKey(projectId, wireId(entity.id)),
        queryFn: ({ signal }) => getApplication(projectId, wireId(entity.id), { signal }),
        staleTime: 0,
      });
      const participant = participantOf(entity, projectId, response.data as StoredApplication | undefined);
      if (participant === undefined) return false;
      if (entity.type === 'pipeline') onShowPipelineEditor(participant);
      else onShowAgentEditor(participant);
      return true;
    },
    [projectId, queryClient, onShowAgentEditor, onShowPipelineEditor],
  );
}
