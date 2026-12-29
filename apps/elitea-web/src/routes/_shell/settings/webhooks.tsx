/**
 * `/settings/webhooks` -> `WebhooksPage`: Outgoing (the registry of webhooks the
 * platform SENDS, #876) and Incoming (the webhooks others call to start a run,
 * ADR-0069), chosen by `?tab=outgoing|incoming`. `/settings/inbound-webhooks`
 * redirects to `?tab=incoming` (`inbound-webhooks.tsx`).
 *
 * The route owns the `Route` definition and a thin component, so the router's
 * lazy code splitter can move the whole screen out of the initial bundle.
 */
import { createFileRoute } from '@tanstack/react-router';

import { pickParams } from '@/routes/-search/params';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';
import { WebhooksPage } from '@/pages/settings/WebhooksPage';

export const Route = createFileRoute('/_shell/settings/webhooks')({
  validateSearch: pickParams('tab'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: WebhooksRoute,
});

function WebhooksRoute() {
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return <WebhooksPage tab={tab} onSelect={(next) => void navigate({ search: (previous) => ({ ...previous, tab: next }) })} />;
}
