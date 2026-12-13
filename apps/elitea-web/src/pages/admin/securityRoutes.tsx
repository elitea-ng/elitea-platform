/**
 * The routes of the Security signals item (ADR-0058 decision 9): one parent
 * route, `/security/signals`, whose component is the page frame and the tab
 * strip (`./SecuritySignals`), and one child route per tab.
 *
 * E5.3 (issue 2405) ships the Overview as the index child. A story that
 * ships a tab (Signals E5.4a, Rules E5.13c, Export E5.10) adds one lazy
 * component and one child below, its row in `./securitySignalTabs.ts`, and
 * nothing else: the console item, the access check and the nav highlight
 * follow the parent (the item's path is the parent's id, and the nav
 * resolves an item from every matched route id).
 *
 * `__tests__/lazyRoutes.test.ts` reads this file too, so each lazy binding
 * here is checked like the ones of `./router.tsx`.
 */
import { createRoute, type AnyRoute } from '@tanstack/react-router';

import { lazyRouteComponent } from '@/shared/lib/chunk-load-guard';

import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';

const AdminSecuritySignals = lazyRouteComponent(() => import('./SecuritySignals'), 'AdminSecuritySignals');
const AdminSecurityOverview = lazyRouteComponent(() => import('./SecurityOverview'), 'AdminSecurityOverview');
const AdminSecurityExport = lazyRouteComponent(() => import('./SecurityExport'), 'AdminSecurityExport');

/** The parent route with its tab children, under `rootRoute`. */
export function securitySignalsRoute(rootRoute: AnyRoute): AnyRoute {
  const parent = createRoute({
    getParentRoute: () => rootRoute,
    path: SECURITY_SIGNALS_CONSOLE.path,
    component: AdminSecuritySignals,
  });
  const overview = createRoute({ getParentRoute: () => parent, path: '/', component: AdminSecurityOverview });
  const exportTab = createRoute({ getParentRoute: () => parent, path: '/export', component: AdminSecurityExport });
  return parent.addChildren([overview, exportTab]);
}
