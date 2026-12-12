import { useEditorPageAccess, type EditorPageAccess } from '@/shared/lib/applicationEditAccess';

import { isPublicAgentsProject } from './isPublicAgentsProject';

/** The agent editor's read-only answer (issue 3509): the public project, or a caller without `application.update`. */
export function useEditApplicationAccess(projectId: string | undefined): EditorPageAccess {
  return useEditorPageAccess(projectId, isPublicAgentsProject(projectId));
}
