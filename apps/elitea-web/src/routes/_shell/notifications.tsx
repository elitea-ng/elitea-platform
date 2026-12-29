/**
 * `/notifications` — the notification centre, reached from the bell.
 *
 * The page itself is `routes/-pages/Notifications.tsx`; this file holds the
 * route definition only (the component is not exported, so the code
 * splitter can lazy-load it, as `tokens.tsx` explains). It sits beside the
 * settings pages, not in their layout. The old address
 * `/settings/notifications` redirects here (`settings/notifications.tsx`).
 */
import { createFileRoute } from '@tanstack/react-router';

import { pickParams } from '@/routes/-search/params';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';
import { NotificationsPage } from '@/routes/-pages/Notifications';

export const Route = createFileRoute('/_shell/notifications')({
  // `notification`: the pushed row to highlight (ADR-0058 E5.8 follow-up).
  validateSearch: pickParams('notification'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: NotificationsPage,
});
