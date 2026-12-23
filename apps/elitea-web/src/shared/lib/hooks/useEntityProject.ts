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

export interface EntityProject {
  /** The entity's own project as a string; undefined when the participant carries none (nothing is then read or written for it). */
  readonly ownProjectId: string | undefined;
  /** The entity lives in the public project. False while that is not known. */
  readonly isPublic: boolean;
  /** The public project's id is settled: the server has answered and there is an id to compare with. */
  readonly known: boolean;
}

/** `entity_meta.project_id` as a string, or undefined when it is missing or blank. */
function ownProjectIdOf(entityProjectId: string | number | null | undefined): string | undefined {
  if (entityProjectId === undefined || entityProjectId === null) return undefined;
  const text = String(entityProjectId).trim();
  return text === '' ? undefined : text;
}

export function useEntityProject(entityProjectId: string | number | null | undefined): EntityProject {
  const { publicProjectId, settled } = usePublicProjectScope();
  const ownProjectId = ownProjectIdOf(entityProjectId);
  const known = settled && publicProjectId !== '';
  return { ownProjectId, known, isPublic: known && ownProjectId !== undefined && ownProjectId === publicProjectId };
}

/** The project whose `application.update` decides: the entity's own, or the selected one when a new entity is being made. */
function editRightsProject(entity: EntityProject, selectedProjectId: string | undefined, isCreateMode: boolean): string | undefined {
  return isCreateMode ? selectedProjectId : entity.ownProjectId;
}

/** Whether the person may change the entity: not a public one, not before the public project is known, not one that names no project (a new entity is always the person's own). */
export function mayEditEntity(entity: EntityProject, hasEditPermission: boolean, isCreateMode: boolean): boolean {
  if (!hasEditPermission) return false;
  return isCreateMode || (entity.known && !entity.isPublic && entity.ownProjectId !== undefined);
}

/** The entity's project state and whether the person may change it: `application.update` in the entity's OWN project (the selected one for a new entity), and `mayEditEntity`. */
export function useEntityEditAccess(
  entityProjectId: string | number | null | undefined,
  selectedProjectId: string | undefined,
  isCreateMode: boolean,
): { readonly entity: EntityProject; readonly canEdit: boolean } {
  const entity = useEntityProject(entityProjectId);
  const { allowed } = useApplicationPermissionState(editRightsProject(entity, selectedProjectId, isCreateMode), PERMISSIONS.applications.update);
  return { entity, canEdit: mayEditEntity(entity, allowed, isCreateMode) };
}
