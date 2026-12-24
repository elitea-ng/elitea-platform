/**
 * What the chat's configuration form reads and may write for the agent or pipeline it opened (issue 3962).
 *
 * The entity lives in ITS project (`entity_meta.project_id`), not necessarily the selected one, and ids are per
 * project: nothing is read or written under the selected project with a foreign id. Where the stored read goes:
 *
 *  - an entity of the PUBLIC project is read through the public route (no project in the path): the scoped read is
 *    gated by `application.details` in that project, which the server resolves from the caller's roles in it, so a
 *    person who is not a member (most people) is refused with 403 and would see an empty form. A public entity is
 *    read-only here, and nothing is read before the public project question is settled;
 *  - any other entity is read in its own project, and a person without `application.update` there reads it but cannot
 *    save it (the reason is shown);
 *  - a read that fails is returned as `loadError` and shown by the form; an empty form never stands in for it.
 *
 * Split out of `useChatPipelineConfig` for its file-length and complexity budgets.
 */
import { useCallback } from 'react';

import { useGetApplication, useGetApplicationVersionDetail } from '@/shared/api/generated/applications/applications';
import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { usePublicApplicationLatest } from '@/shared/api/publicApplicationLatest';
import { useApplicationPermissionState } from '@/shared/lib/applicationEditAccess';
import { mayEditEntity, useEntityProject } from '@/shared/lib/hooks/useEntityProject';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { wireId, type AgentId, type ProjectId, type VersionId } from '@elitea/client-core/ids';

/** The participant identity the chat editor opens an entity with. */
export interface ChatConfigParticipant {
  readonly entity_meta?: { readonly id?: string | number; readonly project_id?: ProjectId } | undefined;
  readonly entity_settings?: { readonly version_id?: VersionId } | undefined;
}

/** Why Save is not offered for an entity that was read: it is public, or the person may not update agents in its project. */
type ChatEntityReadOnlyReason = 'public' | 'noRight';

export interface ChatEntityAccess {
  readonly projectId: string | undefined;
  readonly isPublic: boolean;
  /** The public project question is settled (nothing is read or saved before). */
  readonly known: boolean;
  readonly mayWrite: boolean;
  readonly readOnlyReason: ChatEntityReadOnlyReason | undefined;
}

/** The entity's own project, and what the person may do there. `conversationProjectId` stands in only for a participant that names no project (see `useEntityProject`). */
export function useChatEntityAccess(participant: ChatConfigParticipant | null | undefined, conversationProjectId: string | undefined): ChatEntityAccess {
  const entity = useEntityProject(participant?.entity_meta?.project_id, conversationProjectId);
  const update = useApplicationPermissionState(entity.ownProjectId, PERMISSIONS.applications.update);
  // A failed permission read is not "no permission": the server still refuses a write.
  const allowed = update.allowed || update.failed;
  const mayWrite = mayEditEntity(entity, allowed, false);
  const denied = update.settled && !update.failed && !update.allowed;
  const readOnlyReason: ChatEntityReadOnlyReason | undefined = entity.isPublic ? 'public' : denied ? 'noRight' : undefined;
  return { projectId: entity.ownProjectId, isPublic: entity.isPublic, known: entity.known, mayWrite, readOnlyReason };
}

export interface ChatEntityStoredParams {
  readonly access: ChatEntityAccess;
  readonly applicationId: AgentId | undefined;
  readonly versionId: VersionId | undefined;
  readonly enabled: boolean;
}

type StoredApplication = { readonly name?: string; readonly description?: string };

interface StoredRead {
  readonly version: ApplicationVersionDetail | undefined;
  readonly application: StoredApplication | undefined;
  readonly loadError: unknown;
  readonly refetch: () => void;
}

/** The read in the entity's own project (everything but a public entity). */
function useScopedRead(projectId: string | undefined, applicationId: AgentId | undefined, versionId: VersionId | undefined, enabled: boolean): StoredRead {
  const versionQuery = useGetApplicationVersionDetail(projectId ?? '', wireId(applicationId ?? 0), wireId(versionId ?? 0), { query: { enabled } });
  const applicationQuery = useGetApplication(projectId ?? '', wireId(applicationId ?? 0), { query: { enabled } });
  const refetch = useCallback(() => {
    void versionQuery.refetch();
    void applicationQuery.refetch();
  }, [versionQuery, applicationQuery]);
  // `eliteaFetch` returns the ENVELOPE (see `shared/api/runtimeCapabilities.ts`): reading `query.data` as the body
  // is how a 200 renders empty fields.
  return {
    version: versionQuery.data?.data as ApplicationVersionDetail | undefined,
    application: applicationQuery.data?.data as StoredApplication | undefined,
    loadError: versionQuery.error ?? applicationQuery.error,
    refetch,
  };
}

/** The read of a public entity: the public route, which needs no membership of the public project. */
function usePublicRead(applicationId: AgentId | undefined, enabled: boolean): StoredRead {
  const query = usePublicApplicationLatest(applicationId, enabled);
  const refetch = useCallback(() => {
    void query.refetch();
  }, [query]);
  return { version: query.data?.version_details, application: query.data, loadError: query.error, refetch };
}

export function useChatEntityStored({ access, applicationId, versionId, enabled }: ChatEntityStoredParams) {
  const { projectId, isPublic, known } = access;
  const active = enabled && known && projectId !== undefined && applicationId !== undefined && versionId !== undefined;
  const scoped = useScopedRead(projectId, applicationId, versionId, active && !isPublic);
  const published = usePublicRead(applicationId, active && isPublic);
  return { active, ...(isPublic ? published : scoped) };
}
