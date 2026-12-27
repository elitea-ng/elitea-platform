/**
 * The admin route group (unit A14) — mounted by `src/entries/admin/main.tsx`.
 *
 * CODE-based TanStack Router, not file-based. `vite.config.ts` registers the
 * `tanstackRouter` plugin for the MAIN app target only ("admin and maintenance
 * are plain single-entry SPAs with no route tree"), so there is no
 * `routeTree.gen.ts` for this bundle to import and no `src/routes/**` scan.
 * `createRootRoute`/`createRoute` build the same router by hand, which is the
 * supported alternative and keeps the admin bundle's route set out of the main
 * app's generated tree.
 *
 * `basepath` is `/admin/app`, matching `vite.config.ts`'s `base` and the Go
 * adminui handler's `BasePath` — the handler serves this SPA at that prefix and
 * rewrites its asset URLs to match.
 *
 * LiteLLM has no page: #201 replaced it with Bifrost. The navigation tests
 * derive the legal nav targets from THIS route table so the two cannot drift.
 *
 * The index route RENDERS Users rather than redirecting to `/users`: a `redirect()`
 * here would be type-checked against the MAIN app's generated route ids (the
 * `Register` interface `routeTree.gen.ts` declares is global), which this
 * hand-built tree is not part of. Rendering also spares the extra history entry.
 *
 * ── Code splitting (issue #493) ──────────────────────────────────────────────
 * Every page below is loaded with `lazyRouteComponent`, so each one becomes its
 * own chunk that the browser fetches on navigation. Before this, all eleven
 * pages were static imports, the whole admin application was one 895 KiB gzip
 * entry chunk, and the bundle-budget gate (spec §3.5, 300 KiB initial) failed.
 * The main app gets the same result from `autoCodeSplitting` in the router vite
 * plugin; that plugin reads `src/routes/**` and cannot see this hand-built tree,
 * so the split is written out here.
 *
 * `AdminLayout` stays a STATIC import. It is the root route's component — the
 * nav plus the `<Outlet/>` — so it is on screen for every route, and a lazy load
 * of it would only delay the first paint. `AdminRoutePending` below is static
 * for the same reason: it is what the shell shows while a page chunk is in
 * flight, so a lazy fallback could not render.
 *
 * `lazyRouteComponent` comes from `shared/lib/chunk-load-guard`, not the router
 * package: same function, but a chunk import that fails because the page is
 * being navigated away from does not trigger TanStack's reload (which would
 * replace that navigation). See that module's header.
 */
import { createRootRoute, createRoute, createRouter, Navigate, type AnyRouter } from '@tanstack/react-router';

import { t } from '@/shared/i18n';
import { lazyRouteComponent } from '@/shared/lib/chunk-load-guard';

import { AdminLayout } from './AdminLayout';
import { AdminRolesRedirect } from './AdminRolesRedirect'; // `/roles` opens the Matrix tab of Access
import { securitySignalsRoute } from './securityRoutes'; // Security signals and its tabs (ADR-0058 E5.3)

const ADMIN_BASE_PATH = '/admin/app';

/**
 * The fallback the `<Outlet/>` shows while a page chunk loads. Same shape as
 * the main app's `routes/-ui/RouteStatus.tsx` `RoutePending`: `<output>` carries
 * an implicit `role="status"`, which is what `jsx-a11y/prefer-tag-over-role`
 * asks for and what Testing Library resolves `getByRole('status')` against.
 */
function AdminRoutePending() {
  return <output>{t('routes.pending', 'Loading…')}</output>;
}

/*
 * One lazy component per page. The second argument names the export to take
 * from the module — every admin page uses a named export, not a default one.
 * `AdminUsers` is bound once and shared by the index and `/users` routes, so
 * both resolve the same chunk and the second navigation is already loaded.
 */
const AdminUsers = lazyRouteComponent(() => import('./Users'), 'AdminUsers');
const AdminAuditTrail = lazyRouteComponent(() => import('./AuditTrail'), 'AdminAuditTrail');
const AdminRetention = lazyRouteComponent(() => import('./Retention'), 'AdminRetention');
const AdminProjects = lazyRouteComponent(() => import('./Projects'), 'AdminProjects');
const AdminSecrets = lazyRouteComponent(() => import('./Secrets'), 'AdminSecrets');
const AdminConfiguration = lazyRouteComponent(() => import('./Configuration'), 'AdminConfiguration');
const AdminFeaturesRedirect = lazyRouteComponent(() => import('./AdminFeaturesRedirect'), 'AdminFeaturesRedirect');
/** The circuit breaker is an agent rule now: its old address opens it there. */
function CircuitBreakerMoved() {
  return <Navigate to={"/agent-policies" as never} hash="circuit_breaker" replace />;
}

const AdminAgentPolicies = lazyRouteComponent(() => import('./AgentPolicies'), 'AdminAgentPolicies');
const AdminToolkitSettings = lazyRouteComponent(() => import('./ConfigHomePages'), 'AdminToolkitSettings');
const AdminSchedulesTasks = lazyRouteComponent(
  () => import('./SchedulesTasks'),
  'AdminSchedulesTasks',
);
const AdminAppRequests = lazyRouteComponent(() => import('./AppRequests'), 'AdminAppRequests');
const AdminTasks = lazyRouteComponent(() => import('./Tasks'), 'AdminTasks');
const AdminKillSwitch = lazyRouteComponent(() => import('./KillSwitch'), 'AdminKillSwitch');
const AdminServiceDescriptors = lazyRouteComponent(
  () => import('./ServiceDescriptors'),
  'AdminServiceDescriptors',
);
const AdminToolkitTypes = lazyRouteComponent(() => import('./ToolkitTypes'), 'AdminToolkitTypes');
const AdminGatewayGovernance = lazyRouteComponent(
  () => import('./GatewayGovernance'),
  'AdminGatewayGovernance',
);
const AdminAgentRegistry = lazyRouteComponent(() => import('./AgentRegistry'), 'AdminAgentRegistry');
const AdminGovernanceOverview = lazyRouteComponent(() => import('./CredentialGovernanceOverview'), 'AdminCredentialGovernanceOverview');
const AdminAgentIdentities = lazyRouteComponent(() => import('./AgentIdentities'), 'AdminAgentIdentities');
const AdminCredentialGrants = lazyRouteComponent(() => import('./CredentialGrants'), 'AdminCredentialGrants');
const AdminAgentMandates = lazyRouteComponent(() => import('./AgentMandates'), 'AdminAgentMandates');
const AdminConnectorRequests = lazyRouteComponent(() => import('./ConnectorRequests'), 'AdminConnectorRequests');
const AdminDelegationReview = lazyRouteComponent(() => import('./DelegationReview'), 'AdminDelegationReview');
const AdminCredentialInventory = lazyRouteComponent(() => import('./CredentialInventory'), 'AdminCredentialInventory');
const AdminPermissionTrimming = lazyRouteComponent(() => import('./PermissionTrimming'), 'AdminPermissionTrimming');
const AdminBudgets = lazyRouteComponent(() => import('./Budgets'), 'AdminBudgets');
const AdminBranding = lazyRouteComponent(() => import('./Branding'), 'AdminBranding');
const AdminEmail = lazyRouteComponent(() => import('./Email'), 'AdminEmail');
// Break-glass, since R3.10a (issue 2541).
const AdminBreakGlass = lazyRouteComponent(() => import('./BreakGlass'), 'AdminBreakGlass');
const AdminBreakGlassRequest = lazyRouteComponent(() => import('./BreakGlass'), 'AdminBreakGlassRequest');
// One review after use, since R3.11 (issue 2542).
const AdminBreakGlassReview = lazyRouteComponent(() => import('./BreakGlassReview'), 'AdminBreakGlassReview');
// One plan an agent made (ADR-0064, issue 3821); the server builds this link (`adminplans.ConsolePath`).
const AdminAgentPlan = lazyRouteComponent(() => import('./AgentPlan'), 'AdminAgentPlan');
const AdminAgentPlanSlot = lazyRouteComponent(() => import('./AgentPlanSlot'), 'AdminAgentPlanSlot');
// People and access, and Platform, since R3.6 (issue 2537).
const AdminAccess = lazyRouteComponent(() => import('./Access'), 'AdminAccess');
const AdminIdentityProviders = lazyRouteComponent(() => import('./IdentityProviders'), 'AdminIdentityProviders');
const AdminScim = lazyRouteComponent(() => import('./Scim'), 'AdminScim');
const AdminClientApplications = lazyRouteComponent(() => import('./ClientApplications'), 'AdminClientApplications');
// Models and spend: the seven gateway tabs as pages, since R3.5a (issue 2535).
const AdminLlmProviders = lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminLlmProviders');
const AdminLlmModelsPricing = lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminLlmModelsPricing');
const AdminLlmToolPrices = lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminLlmToolPrices');
const AdminLlmUsage = lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminLlmUsage');
const AdminLlmStatus = lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminLlmStatus');
const AdminLlmLogs = lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminLlmLogs');
const AdminBudgetAlerts = lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminBudgetAlerts');
const AdminAccessHistory = lazyRouteComponent(() => import('./AccessHistory'), 'AdminAccessHistory');

/**
 * The root route renders `AdminLayout` — the nav plus an `<Outlet/>` — rather
 * than the bare `<Outlet/>` it carried until issue #225. All ten pages were
 * reachable only by typing a URL; nothing in the SPA linked any of them.
 */
const rootRoute = createRootRoute({ component: AdminLayout });

/** A page under the root, with no options of its own. */
const pageRoute = (path: string, component: typeof AdminAccess) =>
  createRoute({ getParentRoute: () => rootRoute, path, component });

const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/',
  component: AdminUsers,
});

const usersRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/users',
  component: AdminUsers,
});

const auditTrailRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/audit',
  component: AdminAuditTrail,
});

// Data retention and legal holds (ADR-0042 decision 4, issue 1495).
const retentionRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/retention',
  component: AdminRetention,
});

const rolesRoute = pageRoute('/roles', AdminRolesRedirect);

const projectsRoute = pageRoute('/projects', AdminProjects);
const secretsRoute = pageRoute('/secrets', AdminSecrets);
const configurationRoute = pageRoute('/configuration', AdminConfiguration);
const agentPoliciesRoute = pageRoute('/agent-policies', AdminAgentPolicies);
/** `/features` redirects to Configuration (#4201). */
const featuresRoute = pageRoute('/features', AdminFeaturesRedirect);

const schedulesRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/schedules',
  component: AdminSchedulesTasks,
});

/**
 * `/tasks` is the platform's own background jobs. See `./Tasks.tsx`'s header.
 */
const tasksRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/tasks',
  component: AdminTasks,
});

/**
 * `/kill-switch` is the execution suspensions (ADR-0041 decision 1). See
 * `./KillSwitch.tsx`'s header.
 */
const killSwitchRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/kill-switch',
  component: AdminKillSwitch,
});

const appRequestsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/app-requests',
  component: AdminAppRequests,
});

/**
 * The path is `/service-descriptors`. The reference SPA has no route for this
 * page at all — `routes.js` never declares one and nothing imports
 * `ServiceDescriptorsPage`, so that file is dead code there; the surface an
 * operator reaches is the sibling section embedded in Configuration. This route
 * gives the page a home, and the Configuration section states the same
 * server-declared reason.
 */
const serviceDescriptorsRoute = pageRoute('/service-descriptors', AdminServiceDescriptors);

/** Admin › Toolkits (shared migration 0114): which toolkit TYPES this platform offers, and to which projects. */
const toolkitTypesRoute = pageRoute('/toolkits', AdminToolkitTypes);

/**
 * Admin › Model limits and rules (#218). The Configuration page's Model limits and rules
 * section has always pointed the operator at `/admin/gateway/governance` — an
 * elitea-main REST route with no screen behind it in this SPA. This is that
 * screen; the REST path is unchanged and is what the page calls.
 */
const governanceRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/governance',
  component: AdminGatewayGovernance,
});

/**
 * Admin › Connector requests (ADR-0044 decision 1, #1501). The approval
 * queue of the default-deny connector catalogue. See
 * `./ConnectorRequests.tsx`'s header.
 */
const connectorRequestsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/connector-requests',
  component: AdminConnectorRequests,
});

/**
 * Admin › Delegations awaiting review (ADR-0044 Amendment 1, A1.3; epic 2156
 * story S6). See `./DelegationReview.tsx`'s header.
 */
const delegationReviewRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/delegation-review',
  component: AdminDelegationReview,
});

/** Admin › Credential inventory and Permission trimming (ADR-0044 decision 5, #1501). */
const credentialInventoryRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/credential-inventory',
  component: AdminCredentialInventory,
});

const permissionTrimmingRoute = pageRoute('/permission-trimming', AdminPermissionTrimming);

/** Admin › Agent registry (ADR-0040, #1497), and the governed agent records as its tabs (ADR-0039, issue 4133). */
const agentRegistryRoute = pageRoute('/agent-registry', AdminAgentRegistry);
const agentGovernanceRoute = pageRoute('/agent-governance', AdminGovernanceOverview);
const agentIdentitiesRoute = pageRoute('/agent-identities', AdminAgentIdentities);
const credentialGrantsRoute = pageRoute('/credential-grants', AdminCredentialGrants);
const agentMandatesRoute = pageRoute('/agent-mandates', AdminAgentMandates);

/**
 * Admin › Budgets (gap G4). The per-project and per-member LLM spend limits.
 * The REST routes have existed since #246 and had no caller at all; this is the
 * screen behind them, and the only writer of `gateway.project_budget`'s
 * `budget_period` and `nats_fail_mode` columns.
 */
const budgetsRoute = pageRoute('/budgets', AdminBudgets);

/**
 * Admin › Branding (ADR-0024 WP4). The `branding` section of the platform
 * configuration edited as what it is — a brand pack — with a live preview,
 * asset uploads and font faces. The Configuration page keeps the section's
 * row and points here instead of rendering the generic form over the same
 * keys.
 */
const brandingRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/branding',
  component: AdminBranding,
});

/**
 * Admin › E-mail (gap G7). The relay this deployment sends invitations and
 * notices through. The Configuration page keeps the section's row and points
 * here, and both render the same editor component so they cannot drift.
 */
const emailRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/email',
  component: AdminEmail,
});

/**
 * People and access › Access, Identity providers and SCIM, and Platform ›
 * Client applications (ADR-0059 decision 6, R3.6). The identity and client
 * editors used to be sections of Configuration, whose rows now link here.
 */
const accessRoute = pageRoute('/access', AdminAccess);
const identityProvidersRoute = pageRoute('/identity-providers', AdminIdentityProviders);
const scimRoute = pageRoute('/scim', AdminScim);
const clientApplicationsRoute = pageRoute('/client-applications', AdminClientApplications);
// Break-glass (R3.10a): one request is at the request e-mail's link
// (`adminaccess.ElevationApprovalPath`); sent e-mails hold that path.
const breakGlassRoute = pageRoute('/security/break-glass', AdminBreakGlass);
const breakGlassRequestRoute = pageRoute('/break-glass/requests/$requestId', AdminBreakGlassRequest);
const breakGlassReviewRoute = pageRoute('/break-glass/reviews/$elevationId', AdminBreakGlassReview);

const agentPlanRoute = pageRoute('/plans/$planId', AdminAgentPlan);
const agentPlanSlotRoute = pageRoute('/plans/$planId/slots/$step', AdminAgentPlanSlot);

// Models and spend (R3.5a): `./ModelsSpendPages.tsx`; `/configuration#llm_proxy` redirects.
const llmProvidersRoute = pageRoute('/models/providers', AdminLlmProviders);
const llmModelsPricingRoute = pageRoute('/models/pricing', AdminLlmModelsPricing);
const llmToolPricesRoute = pageRoute('/models/tool-prices', AdminLlmToolPrices);
const llmUsageRoute = pageRoute('/models/usage', AdminLlmUsage);
const llmStatusRoute = pageRoute('/models/status', AdminLlmStatus);
const llmLogsRoute = pageRoute('/models/logs', AdminLlmLogs);
const budgetAlertsRoute = pageRoute('/budgets/alerts', AdminBudgetAlerts);
// Security (R3.17): the access history. `/audit` and `/retention` keep their paths.
const accessHistoryRoute = pageRoute('/security/access-history', AdminAccessHistory);

const adminRouteTree = rootRoute.addChildren([
  brandingRoute,
  emailRoute,
  indexRoute,
  usersRoute,
  auditTrailRoute,
  retentionRoute,
  rolesRoute,
  projectsRoute,
  secretsRoute,
  schedulesRoute,
  tasksRoute,
  killSwitchRoute,
  breakGlassRoute,
  breakGlassRequestRoute,
  breakGlassReviewRoute,
  agentPlanRoute,
  agentPlanSlotRoute,
  appRequestsRoute,
  configurationRoute,
  serviceDescriptorsRoute,
  toolkitTypesRoute,
  featuresRoute,
  agentPoliciesRoute,
  governanceRoute,
  agentRegistryRoute,
  agentGovernanceRoute,
  agentIdentitiesRoute,
  credentialGrantsRoute,
  agentMandatesRoute,
  connectorRequestsRoute,
  delegationReviewRoute,
  credentialInventoryRoute,
  permissionTrimmingRoute,
  budgetsRoute,
  accessRoute,
  identityProvidersRoute,
  scimRoute,
  clientApplicationsRoute,
  llmProvidersRoute,
  pageRoute('/toolkits/settings', AdminToolkitSettings),
  pageRoute('/models/circuit-breaker', CircuitBreakerMoved),
  pageRoute('/models/web-providers', lazyRouteComponent(() => import('./ModelsSpendPages'), 'AdminWebProviders')),
  llmModelsPricingRoute,
  llmToolPricesRoute,
  llmUsageRoute,
  llmStatusRoute,
  llmLogsRoute,
  budgetAlertsRoute,
  accessHistoryRoute,
  securitySignalsRoute(rootRoute),
]);

export function createAdminRouter(): AnyRouter {
  return createRouter({
    routeTree: adminRouteTree,
    basepath: ADMIN_BASE_PATH,
    defaultPreload: 'intent',
    /*
     * Shown from the first frame a page chunk is missing, not after a delay:
     * `defaultPendingMs` defaults to 1000 ms, which would leave the content
     * area blank for a second on a cold load of any page (issue #493).
     * `defaultPendingMinMs` is 0 so a warm, already-loaded chunk does not hold
     * the fallback on screen for its own default of 500 ms.
     */
    defaultPendingComponent: AdminRoutePending,
    defaultPendingMs: 0,
    defaultPendingMinMs: 0,
  });
}
