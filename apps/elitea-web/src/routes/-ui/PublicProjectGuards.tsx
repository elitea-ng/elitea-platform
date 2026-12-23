/**
 * The two route guards that depend on which project is the PUBLIC one
 * (spec §9.3 R1; PERM-058/059). They were `beforeLoad` functions reading the
 * build-time `vite_public_project_id`, a value the server can contradict
 * (#3962); a `beforeLoad` is also synchronous and outside React, so it could
 * not wait for the server's answer. They are components now, so they use the
 * same hook as every other "is this the public project" question and do
 * nothing until the server has answered: no redirect on a guess, and nothing
 * of the guarded page drawn meanwhile. The server's permission checks stay
 * the real protection; this decides only what is shown.
 */
import { Navigate } from '@tanstack/react-router';
import type { ReactNode } from 'react';

import { getConfig } from '@/shared/config';
import { usePublicProjectStatus } from '@/shared/lib/hooks/usePublicProjectId';
import { useSelectedProjectStore } from '@/widgets/app-shell';

/**
 * SkillsGuard (PERM-058): Skills is hidden entirely in the Public project, so
 * a person there is sent to `/chat`.
 */
export function SkillsPublicProjectGuard({ children }: { readonly children: ReactNode }): ReactNode {
  const projectId = useSelectedProjectStore((state) => state.project?.id);
  const { isPublic, settled } = usePublicProjectStatus(projectId);
  if (!settled) return null;
  if (isPublic) return <Navigate to="/chat" replace />;
  return children;
}

/**
 * IntegrationGuard (PERM-059): when the deployment forbids a project's own
 * LLM configurations (`allow_project_own_llms === false`, a strict check),
 * creating one is possible only in the public project; anywhere else the
 * person is sent to the model configuration list.
 */
export function IntegrationProjectGuard({ children }: { readonly children: ReactNode }): ReactNode {
  const projectId = useSelectedProjectStore((state) => state.project?.id);
  const { isPublic, settled } = usePublicProjectStatus(projectId);
  const result = getConfig();
  // Config not resolved is unreachable (`App.tsx` renders `MissingEnvPage`
  // first); `true` is the old `getEnvVar('allow_project_own_llms', true)` default.
  const allowProjectOwnLlms = result.status === 'ok' ? result.config.allow_project_own_llms : true;
  if (allowProjectOwnLlms !== false) return children;
  if (!settled) return null;
  if (!isPublic) return <Navigate to="/settings/model-configuration" replace />;
  return children;
}
