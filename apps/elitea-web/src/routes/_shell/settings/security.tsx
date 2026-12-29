/**
 * `/settings/security` -> `ProjectSecurityContent` page (ADR-0058 E5.11,
 * issue 2413): the selected project's security signals.
 *
 * Same shape as `agent-workforce.tsx`: the route owns nothing but the
 * `Route` definition, so the router's lazy code splitter can move the whole
 * screen out of the initial bundle.
 */
import { createFileRoute } from '@tanstack/react-router';

import { ProjectSecurityContent } from '@/pages/settings/ProjectSecurity';
import { pickParams } from '@/routes/-search/params';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';

export const Route = createFileRoute('/_shell/settings/security')({
  // `project_id`: the project a security signal's link was made for.
  validateSearch: pickParams('project_id'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: SecurityPage,
});

function SecurityPage() {
  const { project_id: linkProjectId } = Route.useSearch();
  return <ProjectSecurityContent linkProjectId={linkProjectId} />;
}
