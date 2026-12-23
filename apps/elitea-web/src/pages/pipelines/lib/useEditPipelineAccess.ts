import { usePublicProjectStatus } from '@/shared/lib/hooks/usePublicProjectId';
import { useEditorPageAccess, type EditorPageAccess } from '@/shared/lib/applicationEditAccess';

/** The pipeline editor's read-only answer (issue 3509): the public project, or a caller without `application.update`. */
export function useEditPipelineAccess(projectId: string | undefined): EditorPageAccess {
  const { isPublic, settled } = usePublicProjectStatus(projectId);
  return useEditorPageAccess(projectId, isPublic, settled);
}

/**
 * The toolbar's action row (Chat and the menu): not on a public view, and not
 * before the permission list answers, so neither role sees the other's
 * controls flash. Outside the page for its complexity budget.
 */
export function showPipelineActions(access: EditorPageAccess, isEditorLoading: boolean): boolean {
  return !isEditorLoading && !access.isPublicView && access.settled;
}
