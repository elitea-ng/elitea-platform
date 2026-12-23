/**
 * Which project a beside-chat entity (an agent or pipeline participant) lives in, and whether that is the public one.
 *
 * Project ids are per project: an entity's id means something only together with its own project
 * (`entity_meta.project_id`), which is a NUMBER in real data and may differ from the project the person has
 * selected. Everything the editors read or write for such an entity addresses `ownProjectId`, never the selected
 * project with a foreign id (issue 3962). The public project is the server's answer (`usePublicProjectScope`),
 * compared as strings; `known` is false while that answer is in flight or when there is none, and a caller must not
 * offer a write until it is true.
 */
import { useApplicationPermissionState } from '../applicationEditAccess';
import { PERMISSIONS } from '../permissions';
import { usePublicProjectScope } from './usePublicProjectId';
import { parseObjectId, type ProjectId } from '@elitea/client-core/ids';

export interface EntityProject {
  /** The entity's own project as a string; undefined when the participant carries none (nothing is then read or written for it). */
  readonly ownProjectId: string | undefined;
  /** The entity lives in the public project. False while that is not known. */
  readonly isPublic: boolean;
  /** The public project question is settled: the server has answered (or failed to). False only while that is in flight. */
  readonly known: boolean;
}

/**
 * `entity_meta.project_id` as a string when it is a project id (a number or a GUID); undefined when it is missing,
 * blank or not a number.
 */
function ownProjectIdOf(entityProjectId: ProjectId | null | undefined): string | undefined {
  if (entityProjectId === undefined || entityProjectId === null) return undefined;
  const id = parseObjectId(typeof entityProjectId === 'string' ? entityProjectId.trim() : entityProjectId);
  return id === null ? undefined : String(id);
}

/**
 * `conversationProjectId` is the project of the chat the entity sits in. A participant row that names no project
 * (older writers stored none, and the add-participant route stores the client's `entity_meta` as it is) is read by
 * the server in the conversation's own project (`participantPublicationSchema` in `repos/conversations.go`), so
 * that is its project here too, named, not the selected project by accident. A participant that names a project
 * always keeps it.
 */
export function useEntityProject(
  entityProjectId: ProjectId | null | undefined,
  conversationProjectId?: string,
): EntityProject {
  const { publicProjectId, settled } = usePublicProjectScope();
  const ownProjectId = ownProjectIdOf(entityProjectId) ?? ownProjectIdOf(conversationProjectId);
  // `settled` is false only while the first answer is in flight. A server that names no public project, or a read
  // that failed with no build-time copy to fall back to, leaves `publicProjectId` empty: then no entity IS public, and
  // people edit their own agents; the server's permission checks stay the protection.
  return { ownProjectId, known: settled, isPublic: publicProjectId !== '' && ownProjectId !== undefined && ownProjectId === publicProjectId };
}

/** The project whose `application.update` decides: the entity's own, or the selected one when a new entity is being made. */
function editRightsProject(entity: EntityProject, selectedProjectId: string | undefined, isCreateMode: boolean): string | undefined {
  return isCreateMode ? selectedProjectId : entity.ownProjectId;
}

/** Whether the person may change the entity: not a public one, not while the public project question is in flight, not one whose project cannot be determined (a new entity is always the person's own). */
export function mayEditEntity(entity: EntityProject, hasEditPermission: boolean, isCreateMode: boolean): boolean {
  if (!hasEditPermission) return false;
  return isCreateMode || (entity.known && !entity.isPublic && entity.ownProjectId !== undefined);
}

/** The entity's project state and whether the person may change it: `application.update` in the entity's OWN project (the selected one for a new entity), and `mayEditEntity`. */
export function useEntityEditAccess(
  entityProjectId: ProjectId | null | undefined,
  selectedProjectId: string | undefined,
  isCreateMode: boolean,
): { readonly entity: EntityProject; readonly canEdit: boolean } {
  const entity = useEntityProject(entityProjectId, selectedProjectId);
  const access = useApplicationPermissionState(editRightsProject(entity, selectedProjectId, isCreateMode), PERMISSIONS.applications.update);
  // A failed permission read is not "no permission" (the editor pages say the same): the server still refuses a write.
  return { entity, canEdit: mayEditEntity(entity, access.allowed || access.failed, isCreateMode) };
}
