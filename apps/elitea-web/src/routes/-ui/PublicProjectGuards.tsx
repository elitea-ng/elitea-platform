/**
 * The route guard that depends on which project is the PUBLIC one (spec §9.3 R1;
 * PERM-059). It was a `beforeLoad` function reading the build-time
 * `vite_public_project_id`, a value the server can contradict (#3962); a
 * `beforeLoad` is also synchronous and outside React, so it could not wait for
 * the server's answer. It is a component now, so it uses the same hook as every
 * other "is this the public project" question and does nothing until the server
 * has answered: no redirect on a guess, and nothing of the guarded page drawn
 * meanwhile. The server's permission checks stay the real protection; this
 * decides only what is shown.
 *
 * `SkillsPublicProjectGuard` (PERM-058) was retired: Skills visibility and
 * access are now governed by backend RBAC (`models.applications.skills.list`).
 */
import { Navigate } from '@tanstack/react-router';
import type { ReactNode } from 'react';

import { getConfig } from '@/shared/config';
import { usePublicProjectStatus } from '@/shared/lib/hooks/usePublicProjectId';
import { useSelectedProjectStore } from '@/widgets/app-shell';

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
