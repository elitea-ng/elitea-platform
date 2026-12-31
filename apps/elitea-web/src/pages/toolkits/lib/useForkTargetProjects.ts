import { useMemo } from 'react';

import type { ForkTargetProject } from '@/features/agent-lifecycle';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { useProjectOptions } from '@/widgets/sidebar';

/**
 * The projects a fork of a skill or a toolkit may copy INTO.
 *
 * Same body as `pages/agents/lib/useForkTargetProjects.ts`, duplicated for the
 * reason `pages/pipelines/lib/useSelectedProjectId.ts` gives for its own twin:
 * the pages are siblings, and a cross-page import is the edge that becomes
 * a cycle the first time the other direction is wanted. Everything that
 * DECIDES anything lives in `features/agent-lifecycle`; what is duplicated is
 * only the widget lookup a feature is not allowed to make
 * (`no-upward-from-features`).
 */
export function useForkTargetProjects(selectedProjectId: string | undefined): readonly ForkTargetProject[] {
  const { projects } = useProjectOptions(usePublicProjectId(), selectedProjectId);
  // `selectedProjectId` is the entity's SOURCE project and is excluded from
  // the result: forking "into" the project the entity already lives in is
  // not a fork target at all (#954).
  return useMemo(
    () =>
      projects
        .filter((project) => String(project.id) !== selectedProjectId)
        .map((project) => ({ id: String(project.id), name: project.name })),
    [projects, selectedProjectId],
  );
}
