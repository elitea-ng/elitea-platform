/**
 * The projects a workspace can be bound to — the same list the sidebar's
 * project switcher shows (`useProjectOptions`, so one query, one cache key).
 */
import { useMemo } from 'react';

import { parseObjectId, type ProjectId } from '@elitea/client-core/ids';

import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { useProjectOptions } from '@/widgets/sidebar';

/** A project a folder can be bound to (the shape `WorkspaceList` takes). */
export interface ProjectChoice {
  id: ProjectId;
  name: string;
}

export function useBindableProjects(): readonly ProjectChoice[] {
  const { projects } = useProjectOptions(usePublicProjectId());
  return useMemo(
    () => projects.filter((project) => !project.suspended).map((project) => ({ id: parseObjectId(project.id) ?? project.id, name: project.name })),
    [projects],
  );
}
