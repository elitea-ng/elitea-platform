/**
 * `/settings/backup` -> `ProjectBackupContent` page (issue 3920).
 *
 * Same shape as `monitoring.tsx`: the route owns nothing but the `Route`
 * definition, so the router's lazy code splitter can move the whole screen
 * out of the initial bundle.
 */
import { createFileRoute } from '@tanstack/react-router';

import { ProjectBackupContent } from '@/pages/settings/ProjectBackup';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';

export const Route = createFileRoute('/_shell/settings/backup')({
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: ProjectBackupContent,
});
