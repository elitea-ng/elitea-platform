import { usePublicProjectStatus } from '@/shared/lib/hooks/usePublicProjectId';
import { useEditorPageAccess, type EditorPageAccess } from '@/shared/lib/applicationEditAccess';

/** The agent editor's read-only answer (issue 3509): the public project, or a caller without `application.update`. */
export function useEditApplicationAccess(projectId: string | undefined): EditorPageAccess {
  const { isPublic, settled } = usePublicProjectStatus(projectId);
  return useEditorPageAccess(projectId, isPublic, settled);
}
