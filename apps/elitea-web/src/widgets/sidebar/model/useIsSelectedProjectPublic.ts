import { usePublicProjectStatus } from '@/shared/lib/hooks/usePublicProjectId';

/**
 * Whether the rail treats the selected project as the public one: the server
 * says so, or it has not answered yet. Until it does, the rows that do not
 * exist in the public project (Skills) stay off and the "+" of a project with
 * no personal space stays off, rather than being drawn and then taken back.
 */
export function useIsSelectedProjectPublic(projectId: string | undefined): boolean {
  const { isPublic, settled } = usePublicProjectStatus(projectId);
  return isPublic || !settled;
}
