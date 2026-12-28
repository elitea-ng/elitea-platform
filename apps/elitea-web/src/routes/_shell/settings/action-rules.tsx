/**
 * `/settings/action-rules` -> `ActionRulesPage`: HTTP and Database, chosen by
 * `?tab=http|database`. A new slug, because neither old one (`http-actions`,
 * `db-actions`) can name both; both redirect here (`http-actions.tsx`,
 * `db-actions.tsx`).
 */
import { createFileRoute } from '@tanstack/react-router';

import { pickParams } from '@/routes/-search/params';
import { RouteError, RoutePending } from '@/routes/-ui/RouteStatus';
import { ActionRulesPage } from '@/pages/settings/ActionRulesPage';

export const Route = createFileRoute('/_shell/settings/action-rules')({
  validateSearch: pickParams('tab'),
  pendingComponent: RoutePending,
  errorComponent: RouteError,
  component: ActionRulesRoute,
});

function ActionRulesRoute() {
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return <ActionRulesPage tab={tab} onSelect={(next) => void navigate({ search: (previous) => ({ ...previous, tab: next }) })} />;
}
