import { useEditorPageAccess, type EditorPageAccess } from '@/shared/lib/applicationEditAccess';

import { isPublicPipelinesProject } from './isPublicPipelinesProject';

/** The pipeline editor's read-only answer (issue 3509): the public project, or a caller without `application.update`. */
export function useEditPipelineAccess(projectId: string | undefined): EditorPageAccess {
  return useEditorPageAccess(projectId, isPublicPipelinesProject(projectId));
}

/**
 * The toolbar's action row (Chat and the menu): not on a public view, and not
 * before the permission list answers, so neither role sees the other's
 * controls flash. Outside the page for its complexity budget.
 */
export function showPipelineActions(access: EditorPageAccess, isEditorLoading: boolean): boolean {
  return !isEditorLoading && !access.isPublicView && access.settled;
}
