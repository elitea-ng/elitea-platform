/**
 * The routes of the Security signals item (ADR-0058 decision 9): one parent
 * route, `/security/signals`, whose component is the page frame and the tab
 * strip (`./SecuritySignals`), and one child route per tab.
 *
 * E5.3 (issue 2405) ships the Overview as the index child; E5.4a (issue
 * 2406) the Signals tab and the `$signalId` address. A story that
 * ships a tab (Signals E5.4a, Rules E5.13c, Responses E5.14c, Export E5.10) adds one lazy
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
const AdminSecuritySignalsTab = lazyRouteComponent(() => import('./SecuritySignalsTab'), 'AdminSecuritySignalsTab');
const AdminSecuritySignalRedirect = lazyRouteComponent(() => import('./SecuritySignalsTab'), 'AdminSecuritySignalRedirect');
const AdminSecurityRules = lazyRouteComponent(() => import('./SecurityRules'), 'AdminSecurityRules');
const AdminSecurityResponses = lazyRouteComponent(() => import('./SecurityResponses'), 'AdminSecurityResponses');
const AdminSecurityExport = lazyRouteComponent(() => import('./SecurityExport'), 'AdminSecurityExport');
const AdminSecuritySignalSettings = lazyRouteComponent(() => import('./ConfigHomePages'), 'AdminSecuritySignalSettings');

/** The parent route with its tab children, under `rootRoute`. */
export function securitySignalsRoute(rootRoute: AnyRoute): AnyRoute {
  const parent = createRoute({
    getParentRoute: () => rootRoute,
    path: SECURITY_SIGNALS_CONSOLE.path,
    component: AdminSecuritySignals,
  });
  const overview = createRoute({ getParentRoute: () => parent, path: '/', component: AdminSecurityOverview });
  // E5.4a (issue 2406): the Signals tab, and one signal's address (the
  // notification link shape), which opens that tab with the signal. A static
  // segment wins over the parameter, so the tabs' own paths never match it.
  const signals = createRoute({ getParentRoute: () => parent, path: '/list', component: AdminSecuritySignalsTab });
  const rulesTab = createRoute({ getParentRoute: () => parent, path: '/rules', component: AdminSecurityRules });
  // E5.14c (issue 2677): the active and recent responses.
  const responsesTab = createRoute({ getParentRoute: () => parent, path: '/responses', component: AdminSecurityResponses });
  const exportTab = createRoute({ getParentRoute: () => parent, path: '/export', component: AdminSecurityExport });
  const settingsTab = createRoute({ getParentRoute: () => parent, path: '/settings', component: AdminSecuritySignalSettings });
  const signal = createRoute({ getParentRoute: () => parent, path: '/$signalId', component: AdminSecuritySignalRedirect });
  return parent.addChildren([overview, signals, rulesTab, responsesTab, exportTab, settingsTab, signal]);
}
