/**
 * ROUTE-060 `/settings/analytics` — analytics dashboard.
 *
 * Wires up the fully implemented `AnalyticsContainer` (features/analytics)
 * to the settings route, supplying `projectId`/`projectName` from the
 * `useSelectedProjectStore` (widgets/app-shell).
 */
import { createFileRoute } from '@tanstack/react-router';

import { pickParams } from '../../-search/params';

import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';
import { AnalyticsContainer } from '@/features/analytics';
import { useSelectedProjectStore } from '@/widgets/app-shell';

export const Route = createFileRoute('/_shell/settings/analytics')({
  // `user_id` opens Analytics › Users on that person (the admin User activity
  // drawer links here, ADR-0058 E10.4b).
  validateSearch: pickParams('user_id'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: AnalyticsPage,
});

function AnalyticsPage() {
  const project = useSelectedProjectStore((s) => s.project);
  const projectId = project?.id;
  const { user_id: userId } = Route.useSearch();
  const initialUserId = /^\d+$/.test(userId) ? userId : undefined;

  if (!project?.name) {
    return <AnalyticsContainer projectId={projectId} initialUserId={initialUserId} />;
  }

  return <AnalyticsContainer projectId={projectId} projectName={project.name} initialUserId={initialUserId} />;
}
