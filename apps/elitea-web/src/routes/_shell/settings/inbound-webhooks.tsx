/**
 * `/settings/inbound-webhooks` -> `InboundWebhooksContent` page (ADR-0069).
 *
 * Same shape as `webhooks.tsx`: the route owns the `Route` definition and a
 * thin component, so the lazy splitter can move the screen out of the initial
 * bundle. The name carries "inbound" because `/settings/webhooks` is the
 * registry of webhooks the platform SENDS.
 */
import { createFileRoute } from '@tanstack/react-router';

import { InboundWebhooksContent } from '@/pages/settings/InboundWebhooks';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';

export const Route = createFileRoute('/_shell/settings/inbound-webhooks')({
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: InboundWebhooksContent,
});
