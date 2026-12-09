/**
 * `/settings/privacy` -> `PrivacyContent` (ADR-0058 E9.6): the person's
 * choice of error reports. The route owns nothing but the `Route`
 * definition, like `devices.tsx`, so the lazy code splitter moves the page
 * out of the initial bundle.
 */
import { createFileRoute } from '@tanstack/react-router';

import { PrivacyContent } from '@/pages/settings/Privacy';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';

export const Route = createFileRoute('/_shell/settings/privacy')({
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: PrivacyContent,
});
