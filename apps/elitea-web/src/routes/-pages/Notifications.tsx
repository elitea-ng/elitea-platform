/**
 * The page component for `/notifications`. It is only the frame: a title,
 * the delivery switches and the feed (`features/notifications/ui/
 * NotificationsFeed.tsx`, which holds everything else).
 */
import Box from '@mui/material/Box';

import { useRouteContext, useSearch } from '@tanstack/react-router';

import { RoutePending } from '@/routes/-ui/RouteStatus';
import { t } from '@/shared/i18n';
import { PageFrame, PageHeader } from '@/shared/ui/page-frame';
import { selectPersonalProjectId } from '@/shared/lib/personalProject';
import { parseHighlightedNotificationId } from '@/features/notifications/lib/table';
import { NotificationsFeed } from '@/features/notifications/ui/NotificationsFeed';
import { SystemNoticesToggle } from '@/features/notifications/ui/SystemNoticesToggle';
import { WebPushToggle } from '@/features/notifications/ui/WebPushToggle';

export function NotificationsPage() {
  const routeContext: unknown = useRouteContext({ strict: false });
  const personalProjectId = selectPersonalProjectId(routeContext);
  // The pushed notification's id (`?notification=<id>`); read loosely so a test route without `validateSearch` works.
  const highlightedId = parseHighlightedNotificationId(useSearch({ strict: false }).notification);

  if (!personalProjectId) return <RoutePending />;

  return (
    <PageFrame>
      <PageHeader title={t('routes.notifications.title', 'Notifications')} />
      {/* The desktop's native notices: a literal MODE test, so the web build drops the switch. */}
      {import.meta.env.MODE === 'desktop' && <SystemNoticesToggle />}
      {/* Web push (ADR-0045): the browser only — the desktop app has native notices. */}
      {import.meta.env.MODE !== 'desktop' && (
        <Box sx={{ '&:empty': { display: 'none' } }}>
          <WebPushToggle projectId={personalProjectId} />
        </Box>
      )}
      <NotificationsFeed projectId={personalProjectId} highlightedId={highlightedId} />
    </PageFrame>
  );
}
