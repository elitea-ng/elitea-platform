/**
 * ROUTE-060 `/settings/analytics` — Activity (the analytics dashboard) and
 * Spend (the budget page that was `/settings/usage`), chosen by
 * `?tab=activity|spend`.
 *
 * `user_id`, `date_from` and `date_to` open Activity on a person and a range
 * (the admin User activity drawer links here, ADR-0058 E10.4b); `scope=user`
 * opens Spend on the caller's own member budget (#6732).
 */
import { createFileRoute } from '@tanstack/react-router';

import { AnalyticsPage } from '@/pages/settings/AnalyticsPage';
import { pickParams } from '@/routes/-search/params';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';

export const Route = createFileRoute('/_shell/settings/analytics')({
  validateSearch: pickParams('tab', 'scope', 'user_id', 'date_from', 'date_to'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: AnalyticsRoute,
});

function AnalyticsRoute() {
  const { tab, scope, user_id: userId, date_from: dateFrom, date_to: dateTo } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <AnalyticsPage
      tab={tab}
      scope={scope}
      userId={userId}
      dateFrom={dateFrom}
      dateTo={dateTo}
      onSelect={(next) => void navigate({ search: (previous) => ({ ...previous, tab: next }) })}
    />
  );
}
