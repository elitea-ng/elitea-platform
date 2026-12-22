/**
 * `/settings/monitoring` -> `MonitoringContent` page (issue 4129).
 *
 * Same shape as `webhooks.tsx`: the route owns nothing but the `Route`
 * definition, so the router's lazy code splitter can move the whole screen
 * out of the initial bundle.
 */
import { createFileRoute } from '@tanstack/react-router';

import { MonitoringContent } from '@/pages/settings/Monitoring';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';

export const Route = createFileRoute('/_shell/settings/monitoring')({
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: MonitoringContent,
});
