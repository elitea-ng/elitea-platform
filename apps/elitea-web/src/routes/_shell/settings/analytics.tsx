/**
 * ROUTE-060 `/settings/analytics` — analytics dashboard.
 *
 * Wires up the fully implemented `AnalyticsContainer` (features/analytics)
 * to the settings route, supplying `projectId`/`projectName` from the
 * `useSelectedProjectStore` (widgets/app-shell).
 */
import { createFileRoute } from '@tanstack/react-router';

import { parseObjectId } from '@elitea/client-core/ids';
import { pickParams } from '../../-search/params';

import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';
import { AnalyticsContainer } from '@/features/analytics';
import { useSelectedProjectStore } from '@/widgets/app-shell';

export const Route = createFileRoute('/_shell/settings/analytics')({
  // `user_id` opens Analytics › Users on that person (the admin User activity
  // drawer links here, ADR-0058 E10.4b).
  validateSearch: pickParams('user_id', 'date_from', 'date_to'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: AnalyticsPage,
});

/** Both bounds valid and in order, or no range at all. */
function linkedRange(dateFrom: string, dateTo: string): { from: Date; to: Date } | undefined {
  const from = new Date(dateFrom);
  const to = new Date(dateTo);
  if (dateFrom === '' || dateTo === '' || Number.isNaN(from.getTime()) || Number.isNaN(to.getTime())) return undefined;
  return from <= to ? { from, to } : undefined;
}

function AnalyticsPage() {
  const project = useSelectedProjectStore((s) => s.project);
  const projectId = project?.id;
  const { user_id: userId, date_from: dateFrom, date_to: dateTo } = Route.useSearch();
  const initialUserId = parseObjectId(userId) ?? undefined;
  const initialRange = linkedRange(dateFrom, dateTo);
  // Keyed on the link, so following another link to this same route re-opens
  // on that person and range instead of keeping the previous one.
  const key = `${initialUserId ?? ''}|${dateFrom}|${dateTo}`;

  return (
    <AnalyticsContainer
      key={key}
      projectId={projectId}
      {...(project?.name ? { projectName: project.name } : {})}
      initialUserId={initialUserId}
      initialRange={initialRange}
    />
  );
}
