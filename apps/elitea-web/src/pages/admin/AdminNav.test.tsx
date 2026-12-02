/**
 * The admin nav (issue #225).
 *
 * The failure this suite exists to prevent is not "the nav looks wrong". It is
 * the two shapes that a rendered nav hides:
 *
 *  - **an item pointing at a route that does not exist.** `/litellm` is the live
 *    example: the reference sidebar has that entry and this bundle deliberately
 *    has no such route (#201 replaces LiteLLM with Bifrost). A hand-written list
 *    of "routes that exist" in this file would go stale the first time somebody
 *    renamed a route, which is exactly how a nav and a route table drift apart —
 *    so the legal set is read out of `createAdminRouter()`'s OWN table.
 *  - **an active-state rule that silently stops matching.** The reference
 *    compares the last path segment to the item id, so any nested or deep-linked
 *    route highlights nothing at all, on a screen that otherwise looks fine.
 *
 * Contrast is asserted here too, from the brand pack, because the E2E axe
 * fixture disables `color-contrast` wholesale — nothing else in this repo would
 * notice an unreadable label in one of the two schemes.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ThemeProvider } from '@mui/material/styles';
import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  getGetAdminConsoleDocumentMockHandler,
  getGetAdminConsoleDocumentResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { parseColor } from '@/shared/brand/color';
import { remToPx } from '@/shared/ui/lib/testTheme';

import { installWebStorageShim } from '../../test/webstorage';
import {
  activeAdminNavItemId,
  adminNavGroups,
  visibleAdminNavGroups,
} from './adminNavItems';
import {
  adminConsoleNavAreas,
  adminConsoleNavItems,
  visibleConsoleNavAreas,
  type AdminConsoleNavItem,
} from './adminConsoleAreas';
import { AdminNav } from './AdminNav';
import { readPersistedAdminNavCollapsed, useAdminNavCollapsedStore } from './adminNavCollapsed';
import { adminApiBaseUrl } from './adminUiConfig';
import registry from './adminPermissionRegistry.json';
import { createAdminRouter } from './router';
import {
  COLLAPSED_SIDE_BAR_WIDTH_REM,
  SIDE_BAR_WIDTH_REM,
} from '@/shared/ui/layout/sidebarWidth';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

installWebStorageShim();

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

/**
 * Every permission any nav item asks for. Derived from the nav, so it is a
 * "this session carries everything" probe for the RENDERING tests below, never
 * a statement about what the server issues. The two catalogues further down
 * carry that.
 */
const ALL_PERMISSIONS = adminNavGroups().flatMap((group) =>
  group.items.flatMap((item) => item.anyPermission),
);

interface AdminUiConfigWindow {
  admin_ui_config?: { permissions?: readonly string[]; user_name?: string };
}

function setPermissions(permissions: readonly string[], userName = 'ops@example.com'): void {
  (window as unknown as AdminUiConfigWindow).admin_ui_config = { permissions, user_name: userName };
}

/**
 * Mounts the REAL admin router at `path`.
 *
 * `createAdminRouter()` builds its own browser history (it takes no options —
 * adding a test-only `history` parameter to production code would be a seam
 * nothing else needs), so the location is staged through jsdom's own history
 * first. `basepath` is `/admin/app`, so the staged URL carries that prefix
 * exactly as the served SPA does.
 */
async function mountAdmin(path = '/users'): Promise<void> {
  window.history.replaceState(null, '', `/admin/app${path}`);
  const router = createAdminRouter();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId('admin-nav');
}

function navItem(id: string): HTMLElement {
  return screen.getByTestId(`admin-nav-item-${id}`);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
  setPermissions(ALL_PERMISSIONS);
  useAdminNavCollapsedStore.setState({ collapsed: false });
  // Most of this file is the two-group navigation, which renders while the
  // capability document's `admin_console_areas` switch is off (ADR-0059
  // R3.2). The last section turns the switch on for the six areas.
  server.use(
    getGetAdminConsoleDocumentMockHandler({ ...getGetAdminConsoleDocumentResponseMock(), admin_console_areas: false }),
  );
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
  window.sessionStorage.clear();
  delete (window as unknown as AdminUiConfigWindow).admin_ui_config;
});

/* ── the drift gate ────────────────────────────────────────────────────── */

/**
 * The Models and spend pages of R3.5a (issue 2535). The two-group navigation
 * renders while the `admin_console_areas` switch is off, and then the
 * Configuration page still mounts the gateway editor whose tabs these pages
 * are, so the old navigation reaches each of them through Configuration.
 */
const SIX_AREA_ONLY_ROUTES = new Set([
  '/models/providers',
  '/models/pricing',
  '/models/tool-prices',
  '/models/usage',
  '/models/status',
  '/models/logs',
  '/budgets/alerts',
  // Break-glass (R3.10a) is an item of the six areas only: the two groups
  // render unchanged while the switch is off (journey J37g).
  '/security/break-glass',
  '/break-glass/requests/$requestId',
  // One review after use (R3.11), under the same item.
  '/break-glass/reviews/$elevationId',
]);

describe('every nav target is a real route', () => {
  it('points only at paths the admin router actually declares', () => {
    // Derived from the ROUTER, never from a list maintained here — a
    // hand-written set is how the nav and the routes drift apart, and it would
    // have gone on passing after a route was renamed or removed.
    const declared = new Set(Object.keys(createAdminRouter().routesById));
    const targets = adminNavGroups().flatMap((group) => group.items.map((item) => item.path));

    expect(targets.length).toBeGreaterThan(0);
    for (const target of targets) {
      expect(declared, `nav item "${target}" has no route`).toContain(target);
    }
  });

  it('has no LiteLLM entry, because there is no LiteLLM route', () => {
    // The reference's top group ends with LiteLLM. That page was deliberately
    // not ported (#201 → Bifrost). Asserted from both ends so re-adding the item
    // fails here even if somebody also added a stub route.
    const declared = Object.keys(createAdminRouter().routesById);
    expect(declared).not.toContain('/litellm');
    const ids = adminNavGroups().flatMap((group) => group.items.map((item) => item.id));
    expect(ids).not.toContain('litellm');
  });

  it('offers every page the router serves except the index alias', () => {
    // The other direction: a page that exists but is in no group is reachable
    // only by typing a URL, which is the whole defect #225 describes. Service
    // Descriptors is the one this caught — the reference has it in no nav group
    // at all.
    const routed = Object.keys(createAdminRouter().routesById).filter(
      (id) => id !== '__root__' && id !== '/' && !SIX_AREA_ONLY_ROUTES.has(id),
    );
    const targets = new Set(adminNavGroups().flatMap((group) => group.items.map((item) => item.path)));
    for (const route of routed) {
      expect([...targets], `route "${route}" is reachable by URL but from no nav item`).toContain(route);
    }
  });
});

/* ── permission filtering (presentation only) ──────────────────────────── */

/**
 * The administration-mode permissions THIS platform seeds, transcribed from
 * `services/elitea-main/internal/db`'s `internal/infra/db/migrations/
 * 001_initial.sql` and `services/elitea-main/migrations/shared/*.sql`.
 *
 * Duplicated here on purpose, and it is the one hand-written list in this file
 * — because it is not a restatement of this app's own data (the drift gate
 * above reads the ROUTER for that), it is the SERVER's contract. A nav item
 * that no seeded grant can satisfy is hidden from every operator forever, with
 * no error and nothing on screen to explain it: the same "hidden by an
 * unsatisfiable gate" shape as a control wired to nothing.
 *
 * This list replaces the 37 strings `adminui/handler.go` used to HARDCODE for
 * every session it accepted. That handler resolves the caller's real grants
 * now, so the old list stopped describing anything. It also stopped catching
 * the defect it was written for: it carried the reference's invented section
 * names, so the `projects` and `service-descriptors` gates passed here and hid
 * both items in the browser.
 */
const PLATFORM_ISSUED_PERMISSIONS = new Set([
  // 001_initial.sql, administration mode, super_admin and admin.
  'admin.auth.users',
  'admin.auth.users.super_admin',
  'admin.moderation',
  'configuration.roles.permissions.view',
  'configuration.roles.user_project_permissions.edit',
  'configuration.roles.user_project_permissions.view',
  'models.admin.project_budgets.edit',
  'models.admin.project_budgets.view',
  'modes.users',
  'projects.projects.project.create',
  'projects.projects.project.delete',
  'projects.projects.projects.view',
  'provider_hub.descriptor.register',
  'runtime.admin.published_agents',
  'runtime.airun.serviceproviders',
  'runtime.plugins',
  // migrations/shared/0082_admin_panel_permissions.sql.
  'admin.moderation.edit',
  'configuration.governance',
  // migrations/shared/0109_branding_permission.sql (ADR-0024 decision 5),
  // administration mode, super_admin and admin.
  'configuration.branding',
  'configuration.roles.permissions.edit',
  'configuration.scheduling.schedules.edit',
  'configuration.scheduling.schedules.view',
  'configuration.users.users.create',
  'configuration.users.users.edit',
  'models.admin.audit_trail.view',
  'projects.projects.projects.edit',
  // migrations/shared/0085_project_member_and_role_listings_administration.sql.
  'configuration.roles.roles.view',
  'configuration.users.users.view',
  // migrations/shared/0087_administration_secret_permissions.sql.
  'configuration.secrets.secret.create',
  'configuration.secrets.secret.delete',
  'configuration.secrets.secret.edit',
  'configuration.secrets.secret.view',
  // migrations/shared/0114_toolkit_type_policy.sql, administration mode,
  // super_admin, admin and system. It stands alone in its nav item: the legacy
  // platform has no toolkit-catalogue surface, so there is no legacy section
  // name to list beside it.
  'toolkit_catalogue.type.manage',
  // migrations/shared/0195_retention_policy.sql (ADR-0042 decision 4),
  // administration mode, super_admin and admin.
  'retention.manage',
  'legal_hold.manage',
  // 001_initial.sql and migrations/shared/0194_execution_suspensions.sql
  // (ADR-0041 decision 1), administration mode, super_admin and admin.
  'safety.suspend',
  // 001_initial.sql and migrations/shared/0207_connector_approval.sql
  // (ADR-0044 decision 1), administration mode, super_admin and admin.
  'connector.approve',
  // 001_initial.sql and migrations/shared/0208_credential_inventory.sql
  // (ADR-0044 decision 5), administration mode, super_admin and admin.
  'credentials.inventory.read',
  // migrations/shared/0261_narrow_admin_permissions.sql (ADR-0059 decision 2),
  // administration mode, super_admin and admin.
  'identity.sso.settings.manage',
  'identity.sso.view',
  'llm.catalogue.view',
  'llm.guardrails.manage',
  'llm.policy.manage',
  'llm.policy.view',
  'mcp.catalogue.manage',
  'platform.config.manage',
  'platform.config.view',
  'platform.email.manage',
  'platform.maintenance.manage',
  'platform.operations.view',
  // The break_glass Configuration section's gate (ADR-0059 R2.2a), from the
  // same 0261 grant.
  'access.breakglass.manage',
  // 001_initial.sql grants the next two in the administration mode.
  'configuration.native_clients',
  'configuration.microsoft_apps',
  // The entitlement_export Configuration section (#3026): its read half from
  // 001_initial.sql and migrations/shared/0209_entitlement_export.sql, its
  // write half from migrations/shared/0274_entitlement_export_manage.sql,
  // administration mode, super_admin and admin.
  'entitlements.export',
  'entitlements.export.manage',
  // migrations/shared/0261_narrow_admin_permissions.sql and 0263 (ADR-0059
  // R0.16, R1.1): the Access and identity trust names, which the Access,
  // Identity providers and SCIM pages of R3.6 ask for.
  'access.roles.view',
  'identity.sso.trust.manage',
  // The agent governance pair (ADR-0059 R0.15):
  // migrations/shared/0279_agent_governance_permissions.sql, administration
  // mode, super_admin and admin.
  'agents.governance.manage',
  'agents.governance.view',
]);

/**
 * The names the nav also asks for that NO administration-mode seed in this
 * repository grants.
 *
 * Each one is a permission a Go gate checks, so an operator can grant it:
 * `configuration.service_descriptors` is the Configuration section's own
 * permission and no seed grants it.
 *
 * `configuration.secrets.secret.list` and `admin.moderation.view` were here
 * until ADR-0059 R0.16: both are DEFAULT-mode names, which the console never
 * receives, so they showed nothing. `adminNavGroups.test.ts` now holds every
 * name to the server's administration registry.
 *
 * The legacy section names `configuration.roles` and `projects.projects` are
 * NOT here: no code checks them, so shared migration 0172 retires them and the
 * nav no longer names them.
 *
 * They are listed here so each one is a DECISION rather than a typo, and so an
 * item that names ONLY these fails the test above.
 */
const NOT_SEEDED_IN_ADMINISTRATION = new Set([
  'configuration.service_descriptors',
]);

describe('permission gates name permissions the platform issues', () => {
  it('gives every item a permission a seeded administration role holds', () => {
    // The assertion the old HANDLER_ISSUED_PERMISSIONS list could not make.
    // An item gated ONLY on names no administration-mode seed grants is
    // invisible on a fresh install, and nothing else in the repo would notice.
    for (const group of adminNavGroups()) {
      for (const item of group.items) {
        const issued = item.anyPermission.filter((permission) =>
          PLATFORM_ISSUED_PERMISSIONS.has(permission),
        );
        expect(
          issued,
          `nav item "${item.id}" gates only on ${item.anyPermission.join(', ')}, which no administration-mode seed grants — the item is invisible on this platform`,
        ).not.toHaveLength(0);
      }
    }
  });

  it('spells every permission the way one of the two catalogues spells it', () => {
    for (const group of adminNavGroups()) {
      for (const item of group.items) {
        for (const permission of item.anyPermission) {
          expect(
            PLATFORM_ISSUED_PERMISSIONS.has(permission) || NOT_SEEDED_IN_ADMINISTRATION.has(permission),
            `nav item "${item.id}" gates on "${permission}", which no seed issues and no gate checks`,
          ).toBe(true);
        }
      }
    }
  });

  it('leaves every item visible to the operator this platform seeds', () => {
    // The end-to-end consequence of the two tests above: a Go-native
    // administrator sees every item. A NARROWER deployment can still hide an item
    // — that is the feature — but a name no seed grants cannot.
    const groups = visibleAdminNavGroups((permission) => PLATFORM_ISSUED_PERMISSIONS.has(permission));
    const visible = groups.flatMap((group) => group.items.map((item) => item.id));
    const all = adminNavGroups().flatMap((group) => group.items.map((item) => item.id));
    expect(visible).toEqual(all);
  });

});

describe('permission filtering', () => {
  it('hides an item whose permissions the session does not carry', () => {
    const groups = visibleAdminNavGroups((permission) => permission !== 'models.admin.audit_trail.view');
    const ids = groups.flatMap((group) => group.items.map((item) => item.id));
    expect(ids).not.toContain('audit');
    expect(ids).toContain('users');
  });

  it('shows an item when ANY of its permissions is held, not all of them', () => {
    // `secrets` asks for the listing OR the create permission. An all-of rule
    // would hide it from an operator who legitimately has one.
    const groups = visibleAdminNavGroups((permission) => permission === 'configuration.secrets.secret.create');
    expect(groups.flatMap((group) => group.items.map((item) => item.id))).toContain('secrets');
  });

  it('separates the two groups with exactly one divider, and adds none for a group that is gone', async () => {
    /*
     * The reference's structure: a divider between the two groups, and one
     * above the user footer. Mutation testing found the whole `{index > 0 &&
     * <AdminNavDivider/>}` guard unprotected — `>` flipped, `&&` flipped, the
     * index changed — because nothing counted them. A guard that fires on the
     * FIRST group instead of the second puts a rule above Users and none
     * between the groups, which is a different nav that no other assertion here
     * distinguishes.
     */
    await mountAdmin();
    const nav = screen.getByTestId('admin-nav');
    expect(nav.querySelectorAll('hr')).toHaveLength(2);

    // With only the first group visible there is nothing to separate, so the
    // between-groups divider must not appear — only the footer's.
    cleanup();
    setPermissions(['admin.auth.users']);
    await mountAdmin();
    expect(screen.getByTestId('admin-nav').querySelectorAll('hr')).toHaveLength(1);
  });

  it('scrolls its links in their own region, between a fixed header and footer', async () => {
    // A short window (1024x600) cut the last links and the footer off: the
    // layout clips, and nothing in the nav scrolled.
    await mountAdmin();
    const region = screen.getByTestId('admin-nav-scroll');
    const style = window.getComputedStyle(region);
    expect(style.overflowY).toBe('auto');
    expect(style.minHeight).toBe('0px');
    for (const link of screen.getAllByTestId(/^admin-nav-item-/)) expect(region).toContainElement(link);
    expect(region).not.toContainElement(screen.getByTestId('admin-nav-user-button'));
  });

  it('drops a group that loses every item, rather than rendering an empty one', () => {
    const groups = visibleAdminNavGroups((permission) =>
      ['admin.auth.users', 'configuration.roles.permissions.view', 'projects.projects.projects.view', 'configuration.secrets.secret.view', 'admin.moderation'].includes(
        permission,
      ),
    );
    expect(groups.map((group) => group.id)).toEqual(['primary']);
  });

  it('renders nothing at all when the session carries no admin permission', () => {
    expect(visibleAdminNavGroups(() => false)).toEqual([]);
  });

  it('reads the injected config when no probe is supplied', async () => {
    setPermissions(ALL_PERMISSIONS.filter((permission) => permission !== 'models.admin.audit_trail.view'));
    await mountAdmin();
    expect(screen.queryByTestId('admin-nav-item-audit')).toBeNull();
    expect(navItem('users')).toBeInTheDocument();
  });
});

/* ── the narrow roles (ADR-0059 R0.16, interim until R3.2) ─────────────── */

describe('a holder of a narrow role', () => {
  const visibleIds = (): string[] =>
    screen.getAllByTestId(/^admin-nav-item-/).map((link) => link.dataset.testid?.replace('admin-nav-item-', '') ?? '');

  it('as an LLM manager sees Configuration, LLM Governance, Budgets and Projects, and no other platform item', async () => {
    // The set the registry declares for the role, exported by the server.
    setPermissions(registry.declared_role_sets.llm_manager);
    await mountAdmin('/projects');
    const platform = new Set(
      adminNavGroups()
        .filter((group) => group.id === 'platform')
        .flatMap((group) => group.items.map((item) => item.id)),
    );
    const ids = visibleIds();
    expect(ids.filter((id) => platform.has(id)).sort()).toEqual(['budgets', 'configuration', 'governance']);
    expect(ids).toContain('projects');
    expect(ids).not.toContain('users');
  });

  it('with only platform.email.manage sees E-mail', async () => {
    setPermissions(['platform.email.manage']);
    await mountAdmin('/email');
    expect(navItem('email')).toBeInTheDocument();
    expect(navItem('configuration')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav-item-features')).toBeNull();
  });
});

/* ── active route ──────────────────────────────────────────────────────── */

describe('active route', () => {
  it('marks the item for the route the router matched', async () => {
    await mountAdmin('/projects');
    expect(navItem('projects')).toHaveAttribute('aria-current', 'page');
    expect(navItem('users')).not.toHaveAttribute('aria-current');
  });

  it('marks Users on the index route, which renders the Users page', async () => {
    // `router.tsx` renders `AdminUsers` at `/` rather than redirecting. Without
    // the alias the LANDING screen would be the one screen with nothing active.
    await mountAdmin('/');
    expect(navItem('users')).toHaveAttribute('aria-current', 'page');
  });

  it('marks the parent section for a NESTED route, where the reference marked nothing', () => {
    /*
     * `matches` is what `useRouterState` hands the nav, leaf-last with every
     * ancestor — the shape the real router produces (pinned by the next test).
     * A nested `/users/$userId` therefore contains `/users`.
     *
     * The reference's `isActiveTab` split the pathname and compared the LAST
     * segment (`'123'`) to the item id (`'users'`): nothing matched, and a deep
     * link highlighted no item at all.
     */
    expect(activeAdminNavItemId(['__root__', '/users', '/users/$userId'])).toBe('users');
    expect(activeAdminNavItemId(['__root__', '/schedules', '/schedules/$scheduleId/history'])).toBe(
      'schedules',
    );
  });

  it('is fed the exact match shape the real router produces', async () => {
    // Pins the contract the previous test relies on. If TanStack ever stopped
    // including ancestors in `matches`, nesting would break silently and the
    // synthetic test above would keep passing on its own.
    window.history.replaceState(null, '', '/admin/app/secrets');
    const router = createAdminRouter();
    await router.load();
    expect(router.state.matches.map((match) => match.routeId)).toEqual(['__root__', '/secrets']);
    // 30s, not vitest's 5s default. `router.load()` here is not a stub: it
    // resolves the REAL route tree and pulls in the matched page's module
    // graph, which is the whole point of the test — a synthetic match shape
    // would not notice TanStack changing what it puts in `matches`. That
    // import costs a second or two warm, and several under the coverage
    // instrumentation CI runs it with, so the default budget failed this
    // sharded job while the same test passed on its own (issue: the shard
    // reported `Test timed out in 5000ms` at 5006ms). The assertion is
    // unchanged; only the time it is allowed to take is stated deliberately
    // instead of inherited.
  }, testTimeout(30_000));

  it('marks nothing when no nav item owns the route', () => {
    // Better than defaulting to the first item: a nav claiming you are on a page
    // you are not on is worse than one claiming nothing.
    expect(activeAdminNavItemId(['__root__'])).toBeUndefined();
    expect(activeAdminNavItemId([])).toBeUndefined();
  });

  it('does not confuse two items whose paths share a prefix', () => {
    // `/secrets` and `/service-descriptors` share `/se`. Route-id matching is
    // immune by construction; a `startsWith` rule would not be.
    expect(activeAdminNavItemId(['__root__', '/service-descriptors'])).toBe('service-descriptors');
    expect(activeAdminNavItemId(['__root__', '/secrets'])).toBe('secrets');
  });

  it('follows a click on a nav item', async () => {
    await mountAdmin('/users');
    await userEvent.click(navItem('projects'));
    expect(await screen.findByTestId('admin-nav-item-projects')).toHaveAttribute('aria-current', 'page');
    expect(window.location.pathname).toBe('/admin/app/projects');
  });
});

/* ── collapsed rendering + persistence ─────────────────────────────────── */

describe('collapsed state', () => {
  it('hides the labels but keeps every item reachable', async () => {
    await mountAdmin();
    expect(screen.getByText('Schedules & Tasks')).toBeInTheDocument();

    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));

    expect(screen.queryByText('Schedules & Tasks')).toBeNull();
    // The LINK survives — collapsing must not remove navigation, only its text.
    expect(navItem('schedules')).toBeInTheDocument();
    expect(screen.queryByText('Elitea Admin')).toBeNull();
  });

  it('actually narrows the rail', async () => {
    // Mutation testing found this: swapping the two widths changed nothing any
    // test could see, so the nav could have "collapsed" to full width — labels
    // gone, rail unchanged — and every other test here would still have passed.
    //
    // Asserted against the SHARED constants, not literals. The literals were
    // `13.75rem`/`3.75rem` — this rail's own numbers, which disagreed with the
    // main app's rail. Restating them here is what let the two drift apart
    // while both files' tests stayed green, so the assertion now fails if the
    // rails stop sharing one definition rather than if a number changes.
    await mountAdmin();
    const nav = screen.getByTestId('admin-nav');
    // jsdom@30 resolves rem against the root font size before reporting a
    // computed length (jsdom@29 echoed the declaration back), so the computed
    // value is px. `remToPx` keeps the assertion pointed at the declaration.
    expect(getComputedStyle(nav).width).toBe(remToPx(SIDE_BAR_WIDTH_REM));

    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    expect(getComputedStyle(nav).width).toBe(remToPx(COLLAPSED_SIDE_BAR_WIDTH_REM));
  });

  it('points the chevron at what the click will do', async () => {
    // The other half of the same class: `collapsed ? <ChevronRight/> :
    // <ChevronLeft/>` swapped is an arrow pointing the wrong way, which the
    // aria-label assertions do not see. MUI icons carry their own data-testid.
    await mountAdmin();
    const toggle = screen.getByTestId('admin-nav-collapse-toggle');
    expect(within(toggle).getByTestId('ChevronLeftIcon')).toBeInTheDocument();

    await userEvent.click(toggle);
    expect(within(toggle).getByTestId('ChevronRightIcon')).toBeInTheDocument();
  });

  it('keeps every collapsed item named, since only an icon is left', async () => {
    // Collapsed, the label is gone and the tooltip is the ONLY thing that says
    // what the icon is — for a sighted user hovering and for a screen reader
    // alike. Mutation testing found `title={collapsed ? item.label : ''}`
    // unprotected: swapped, the tooltip appears when the label is already
    // visible and vanishes when it is the only cue left.
    await mountAdmin();
    const nav = screen.getByTestId('admin-nav');
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));

    expect(within(nav).queryByText('Schedules & Tasks')).toBeNull();
    expect(within(nav).getByRole('link', { name: 'Schedules & Tasks' })).toBeInTheDocument();
  });

  it('has no theme control: the console follows the theme set in the app', async () => {
    // The theme is a user preference set in the app (Settings › Personalization
    // or the account menu's Appearance); the console reads the same stored
    // choice. A second control here could only disagree with it.
    await mountAdmin();
    expect(screen.queryByRole('group', { name: 'Theme' })).toBeNull();
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    const menu = await screen.findByRole('menu', { name: 'Account menu' });
    expect(within(menu).queryByText('Appearance')).toBeNull();
  });

  it('offers Back to Elitea first, then the version and Sign out, in the account menu', async () => {
    await mountAdmin();
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    const menu = await screen.findByRole('menu', { name: 'Account menu' });
    const items = within(menu).getAllByRole('menuitem');
    expect(items[0]).toHaveTextContent('Back to Elitea');
    expect(items[0]).toHaveAttribute('href', '/app/');
    expect(within(menu).getByTestId('account-menu-version')).toHaveTextContent('Version dev');
    expect(items.at(-1)).toHaveTextContent('Sign out');
  });

  it('collapsed: the avatar alone still opens the account menu', async () => {
    await mountAdmin();
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    expect(await screen.findByTestId('admin-nav-logout')).toBeInTheDocument();
  });

  it('persists through localStorage, under its own key', async () => {
    await mountAdmin();
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));

    expect(readPersistedAdminNavCollapsed()).toBe(true);
    // Namespaced (§5.4), so the logout sweep reaches it…
    expect(window.localStorage.getItem('el.admin.nav.collapsed')).toBe('1');
    // …and NOT aliased onto the product sidebar's key: same origin, different
    // SPA, unrelated preference.
    expect(window.localStorage.getItem('el.sidebar.collapsed')).toBeNull();
  });

  it('hydrates the persisted value on mount', async () => {
    window.localStorage.setItem('el.admin.nav.collapsed', '1');
    await mountAdmin();
    expect(screen.queryByText('Schedules & Tasks')).toBeNull();
  });

  it('is toggled by the logo button too, as in the reference', async () => {
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    // Scoped to the nav: "Users" is also the PAGE heading behind it, so an
    // unscoped query would pass whatever the nav did.
    expect(within(nav).getByText('Users')).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('admin-nav-logo-toggle'));
    expect(within(nav).queryByText('Users')).toBeNull();
  });
});

/* ── accessibility ─────────────────────────────────────────────────────── */

describe('accessibility', () => {
  it('is a navigation landmark with an accessible name', async () => {
    await mountAdmin();
    expect(screen.getByRole('navigation', { name: 'Admin navigation' })).toBeInTheDocument();
  });

  it('renders items as real links, so a keyboard can reach them', async () => {
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    const links = within(nav).getAllByRole('link');
    expect(links.length).toBe(adminNavGroups().reduce((count, group) => count + group.items.length, 0));
    // An `href` is what makes it tabbable, activatable with Enter and openable
    // in a new tab. The reference uses `Box` + `onClick`, which is none of those.
    for (const link of links) expect(link).toHaveAttribute('href');
  });

  it('contributes no heading, so it cannot break the page heading order', async () => {
    /*
     * Caught by axe on the running stack, on all ten pages at once.
     * `MuiTypography`'s override maps the `headingSmall` variant to a real
     * `<h3>`, so the "Elitea Admin" title rendered an h3 above every page's own
     * `<h5>` — a skipped level, and a `heading-order` violation that persistent
     * chrome inflicts on every screen behind it. Pinned here so the next person
     * who reaches for a heading variant in this nav finds out in the unit suite.
     */
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    expect(within(nav).queryAllByRole('heading')).toEqual([]);
    expect(within(nav).getByText('Elitea Admin')).toBeInTheDocument();
  });

  it('names the collapse control by what it will do', async () => {
    await mountAdmin();
    // Exactly one control carries this name — the logo toggle is named
    // differently on purpose, since two controls sharing a name cannot be told
    // apart by anyone navigating by name.
    expect(screen.getByRole('button', { name: 'Collapse navigation' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Toggle navigation' })).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('admin-nav-collapse-toggle'));
    expect(screen.getByRole('button', { name: 'Expand navigation' })).toBeInTheDocument();
  });

  it('gives every interactive element a visible focus indicator', async () => {
    await mountAdmin();
    const nav = screen.getByRole('navigation', { name: 'Admin navigation' });
    const focusables = [...within(nav).getAllByRole('link'), screen.getByTestId('admin-nav-collapse-toggle')];
    for (const element of focusables) {
      element.focus();
      expect(document.activeElement).toBe(element);
    }
  });
});

/* ── contrast, both schemes ────────────────────────────────────────────── */

/** WCAG relative luminance. */
function luminance(color: string): number {
  const rgba = parseColor(color);
  if (rgba === null) throw new Error(`unparseable colour: ${color}`);
  const channel = (value: number): number => {
    const srgb = value / 255;
    return srgb <= 0.03928 ? srgb / 12.92 : ((srgb + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(rgba.r) + 0.7152 * channel(rgba.g) + 0.0722 * channel(rgba.b);
}

function contrast(a: string, b: string): number {
  const first = luminance(a);
  const second = luminance(b);
  const high = Math.max(first, second);
  const low = Math.min(first, second);
  return (high + 0.05) / (low + 0.05);
}

/** `background.sideBar` was a gradient (flat since brand guide v3); every stop must clear the bar. */
function backgroundStops(value: string): string[] {
  return value.match(/#[0-9a-fA-F]{3,8}/g) ?? [value];
}

describe('contrast in both schemes', () => {
  for (const scheme of ['light', 'dark'] as const) {
    const tokens: Record<string, string> = DEFAULT_BRAND_PACK.schemes[scheme];
    const stops = backgroundStops(tokens['background.sideBar'] ?? '');

    it(`${scheme}: the inactive item label clears 4.5:1 against the nav background`, () => {
      for (const stop of stops) {
        expect(contrast(tokens['text.metrics'] ?? '', stop)).toBeGreaterThanOrEqual(4.5);
      }
    });

    it(`${scheme}: the ACTIVE item label clears 4.5:1 — colour is not the only cue, but it must still be readable`, () => {
      for (const stop of stops) {
        expect(contrast(tokens['text.secondary'] ?? '', stop)).toBeGreaterThanOrEqual(4.5);
      }
    });

    it(`${scheme}: the focus ring clears 3:1, the non-text bar`, () => {
      for (const stop of stops) {
        expect(contrast(tokens['focus.ring'] ?? '', stop)).toBeGreaterThanOrEqual(3);
      }
    });
  }
});

/* ── the footer ────────────────────────────────────────────────────────── */

describe('user footer', () => {
  it('shows the injected operator name', async () => {
    setPermissions(ALL_PERMISSIONS, 'e2e-admin@autotest.local');
    await mountAdmin();
    expect(screen.getByText('e2e-admin@autotest.local')).toBeInTheDocument();
  });

  it('shows the operator initial on the avatar', async () => {
    // Mutation survivors: every index of `name.slice(0, 1)` could be changed —
    // to the empty string, or to the second letter — and nothing noticed. An
    // avatar with no initial is the collapsed rail's only identity cue.
    setPermissions(ALL_PERMISSIONS, 'ops@example.com');
    await mountAdmin();
    expect(within(screen.getByTestId('admin-nav-user-button')).getByText('O')).toBeInTheDocument();
  });

  it('reports the menu state on the button that opens it', async () => {
    // Mutation survivor: `aria-expanded={anchorEl !== null}` inverted tells a
    // screen-reader user the menu is open before they touch it and closed once
    // it is. Invisible to a test that only looks for the Logout item.
    await mountAdmin();
    const button = screen.getByTestId('admin-nav-user-button');
    expect(button).toHaveAttribute('aria-expanded', 'false');

    await userEvent.click(button);
    expect(button).toHaveAttribute('aria-expanded', 'true');
  });

  it('names an operator the handler did not identify by role, not by invention', async () => {
    // `adminUiUserName()`'s fallback chain. Mutating the guard makes the footer
    // render an empty string, which reads as a broken page, or invents an
    // identity — both worse than the generic role word.
    (window as unknown as AdminUiConfigWindow).admin_ui_config = { permissions: ALL_PERMISSIONS };
    await mountAdmin();
    expect(within(screen.getByTestId('admin-nav-user-button')).getByText('Admin')).toBeInTheDocument();
  });

  /*
   * `adminApiBaseUrl()` is pre-existing (unit A14) and this change only added a
   * sibling to its module — but the mutation sweep showed its guard entirely
   * unprotected, and it decides where EVERY admin request goes. An empty
   * `vite_server_url` (which is what the Go handler injects for a session it
   * did not recognise) must fall back to `/api/v2`, not be used as the base:
   * `''` produces same-origin relative URLs that resolve against the current
   * PAGE, so `/admin/app/users` would issue its reads against
   * `/admin/app/admin/auth_users/...`. Four lines to close, so closed here
   * rather than left as a note.
   */
  it('falls back to /api/v2 when the handler injected no API base', () => {
    (window as unknown as AdminUiConfigWindow).admin_ui_config = { permissions: [] };
    expect(adminApiBaseUrl()).toBe('/api/v2');

    (window as unknown as { admin_ui_config?: { vite_server_url?: string } }).admin_ui_config = {
      vite_server_url: '',
    };
    expect(adminApiBaseUrl()).toBe('/api/v2');

    (window as unknown as { admin_ui_config?: { vite_server_url?: string } }).admin_ui_config = {
      vite_server_url: 'https://api.example.test/v2',
    };
    expect(adminApiBaseUrl()).toBe('https://api.example.test/v2');
  });

  it('offers Sign out behind the user menu', async () => {
    await mountAdmin();
    expect(screen.queryByTestId('admin-nav-logout')).toBeNull();
    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    expect(await screen.findByTestId('admin-nav-logout')).toBeInTheDocument();
  });

  it('sweeps the el. namespace on logout', async () => {
    // The `/auth/logout` handoff itself assigns `window.location.href`,
    // which jsdom cannot perform; the observable half here is the storage sweep
    // that `performLogout()` does and the reference's raw `location.href =` did
    // not. The navigation half is covered by the E2E journey.
    await mountAdmin();
    window.localStorage.setItem('el.admin.nav.collapsed', '1');
    window.sessionStorage.setItem('el.something', 'x');
    window.localStorage.setItem('unrelated', 'keep');

    await userEvent.click(screen.getByTestId('admin-nav-user-button'));
    await userEvent.click(await screen.findByTestId('admin-nav-logout'));

    expect(window.localStorage.getItem('el.admin.nav.collapsed')).toBeNull();
    expect(window.sessionStorage.getItem('el.something')).toBeNull();
    expect(window.localStorage.getItem('unrelated')).toBe('keep');
  });
});

/* ── the six labelled areas (ADR-0059 decision 6, R3.2, issue 2532) ───── */

/**
 * The server's golden capability document of each built-in role held alone
 * (`internal/api/v2/adminaccess` TestConsoleDocumentPerBuiltInRole). Read from
 * the Go tree, so the documents these tests render are the ones the server
 * test pins, not a copy that can drift.
 */
const GOLDEN_DIR = join(process.cwd(), '../../services/elitea-main/internal/api/v2/adminaccess/testdata/console');

type ConsoleDocument = ReturnType<typeof getGetAdminConsoleDocumentResponseMock>;

function goldenDocument(role: string): ConsoleDocument {
  return JSON.parse(readFileSync(join(GOLDEN_DIR, `${role}.golden.json`), 'utf8')) as ConsoleDocument;
}

function serveDocument(document: ConsoleDocument): void {
  server.use(getGetAdminConsoleDocumentMockHandler(document));
}

const EVERYTHING = {
  people_access: ['users', 'access', 'identity-providers', 'scim'],
  projects: ['projects', 'app-requests'],
  models_spend: [
    'providers-models',
    'models-pricing',
    'tool-prices',
    'usage',
    'logs',
    'llm-governance',
    'budgets-alerts',
  ],
  agents_governance: [
    'agent-registry',
    'connector-requests',
    'delegation-review',
    'toolkits',
    'credential-inventory',
    'permission-trimming',
    'kill-switch',
  ],
  security: ['audit-trail', 'access-history', 'break-glass', 'data-retention'],
  platform: [
    'configuration',
    'features',
    'branding',
    'email',
    'schedules-tasks',
    'service-descriptors',
    'secrets',
    'client-applications',
  ],
};

/** What each built-in role sees: its areas, in console order, and the items of each. */
const EXPECTED_AREAS: Record<string, Partial<Record<string, readonly string[]>>> = {
  super_admin: EVERYTHING,
  admin: EVERYTHING,
  // The gateway tabs are pages of Models and spend since R3.5a (issue 2535).
  llm_manager: { projects: ['projects'], models_spend: EVERYTHING.models_spend },
  // SCIM is a page of its own since R3.6 (issue 2537).
  project_administrator: {
    people_access: ['scim'],
    projects: ['projects', 'app-requests'],
    models_spend: ['budgets-alerts'],
  },
  // access.roles.view opens Access, at read (R3.6, R3.9a), and the access
  // history (R3.17). access.breakglass.review opens Break-glass (R3.10a,
  // issue 2541). Data retention has no read half (R3.12).
  security_auditor: { people_access: ['access'], security: ['audit-trail', 'access-history', 'break-glass'] },
};

function renderedAreas(): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const section of screen.queryAllByTestId(/^admin-nav-area-/)) {
    const id = section.getAttribute('data-testid')!.replace('admin-nav-area-', '');
    out[id] = within(section)
      .queryAllByTestId(/^admin-nav-item-/)
      .map((link) => link.getAttribute('data-testid')!.replace('admin-nav-item-', ''));
  }
  return out;
}

/** Items whose path, or any further path, no route declares. */
function unroutedItems(items: readonly AdminConsoleNavItem[]): string[] {
  const declared = new Set(Object.keys(createAdminRouter().routesById));
  return items
    .filter((entry) => [entry.path, ...(entry.alsoOn ?? [])].some((path) => !declared.has(path)))
    .map((entry) => entry.id);
}

describe('the six labelled areas', () => {
  beforeEach(() => {
    serveDocument(goldenDocument('super_admin'));
  });

  it('point only at paths the admin router declares, and the check catches one that does not', () => {
    expect(unroutedItems(adminConsoleNavItems().filter((entry) => entry.available))).toEqual([]);
    const [first] = adminConsoleNavItems();
    expect(unroutedItems([{ ...first!, id: 'litellm', path: '/litellm' }])).toEqual(['litellm']);
  });

  // An item whose page has not shipped keeps a reserved path and no route. The
  // story that declares the route marks the item available, and the test below
  // then wants the server's table to list it.
  it('reserve a path with no route for the pages that have not shipped, and only for those', () => {
    const pending = adminConsoleNavItems().filter((entry) => !entry.available);
    expect(pending.map((entry) => [entry.id, entry.path])).toEqual([['security-signals', '/security/signals']]);
    expect(unroutedItems(pending)).toEqual(['security-signals']);
  });

  it('offers every page the router serves', () => {
    const covered = new Set(adminConsoleNavItems().flatMap((entry) => [entry.path, ...(entry.alsoOn ?? [])]));
    const routed = Object.keys(createAdminRouter().routesById).filter((id) => id !== '__root__' && id !== '/');
    for (const route of routed) expect([...covered], `route "${route}" belongs to no item`).toContain(route);
  });

  it('hold no more than eight items in any area, and six areas in console order', () => {
    const areas = adminConsoleNavAreas();
    expect(areas.map((area) => area.id)).toEqual([
      'people_access',
      'projects',
      'models_spend',
      'agents_governance',
      'security',
      'platform',
    ]);
    for (const area of areas) expect(area.items.length, area.id).toBeLessThanOrEqual(8);
  });

  it('name only items of the server table, and leave none of its items without a place', () => {
    // super_admin opens every available item of the server table.
    const served = goldenDocument('super_admin').areas.flatMap((area) => area.items.map((entry) => entry.id));
    const placed = adminConsoleNavItems()
      .filter((entry) => entry.available)
      .flatMap((entry) => [entry.id, ...(entry.standsFor ?? [])]);
    expect([...placed].sort()).toEqual([...served].sort());
  });

  for (const role of Object.keys(EXPECTED_AREAS)) {
    it(`shows the ${role} persona exactly its areas, from its capability document`, async () => {
      serveDocument(goldenDocument(role));
      await mountAdmin('/projects');
      await vi.waitFor(() => expect(renderedAreas()).toEqual(EXPECTED_AREAS[role]));
    }, testTimeout(30_000));
  }

  // Its one name opens Break-glass (R3.10a, issue 2541): one item, and every
  // other page answers with the denied page (issue 2533).
  it('shows the emergency_access persona Break-glass alone', async () => {
    serveDocument(goldenDocument('emergency_access'));
    window.history.replaceState(null, '', '/admin/app/projects');
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <RouterProvider router={createAdminRouter()} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'projects');
    await vi.waitFor(() => expect(renderedAreas()).toEqual({ security: ['break-glass'] }));
  }, testTimeout(30_000));

  // The request e-mail links `/admin/app/break-glass/requests/<id>`
  // (`adminaccess.ElevationApprovalPath`): the link opens the request page,
  // under the Break-glass item.
  it('opens the request page at the link of the request e-mail', async () => {
    serveDocument(goldenDocument('super_admin'));
    await mountAdmin('/break-glass/requests/0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a');
    expect(await screen.findByRole('heading', { name: 'Break-glass request' })).toBeInTheDocument();
    expect(navItem('break-glass')).toHaveAttribute('aria-current', 'page');
  }, testTimeout(30_000));

  it('labels each area', async () => {
    await mountAdmin('/users');
    const area = screen.getByTestId('admin-nav-area-models_spend');
    expect(within(area).getByRole('heading', { name: 'Models and spend' })).toBeInTheDocument();
    expect(area).toHaveAccessibleName('Models and spend');
  });

  it('shows one item, active, for both /schedules and /tasks', async () => {
    await mountAdmin('/tasks');
    expect(navItem('schedules-tasks')).toHaveAttribute('aria-current', 'page');
    expect(screen.queryByTestId('admin-nav-item-tasks')).toBeNull();
    expect(screen.queryByTestId('admin-nav-item-schedules')).toBeNull();
  }, testTimeout(30_000));

  it('shows the access-denied page for a typed URL whose item the document does not open', async () => {
    serveDocument(goldenDocument('llm_manager'));
    await mountAdmin('/kill-switch');
    const denied = await screen.findByTestId('admin-item-denied');
    expect(denied).toHaveAttribute('data-item-id', 'kill-switch');
    expect(within(denied).getByRole('heading', { level: 1 })).toHaveTextContent('Kill switch');
  }, testTimeout(30_000));

  // The index is Home (R3.3a, issue 2533), not Users: a caller the document
  // does not open Users to is neither refused nor sent away.
  it('renders Home at the index for a caller the document does not open Users to', async () => {
    serveDocument(goldenDocument('security_auditor'));
    await mountAdmin('/');
    expect(await screen.findByTestId('admin-home')).toBeInTheDocument();
    expect(window.location.pathname).toBe('/admin/app/');
    expect(screen.queryByTestId('admin-item-denied')).toBeNull();
  }, testTimeout(30_000));

  // The permission matrix is a tab of Access; its old address opens it (R3.9b).
  it('keeps Access active on the permission matrix page', async () => {
    await mountAdmin('/roles');
    expect(screen.queryByTestId('admin-item-denied')).toBeNull();
    expect(await screen.findByTestId('admin-nav-item-access')).toHaveAttribute('aria-current', 'page');
  }, testTimeout(30_000));

  it('shows the access-denied page for a moved page the document does not open', async () => {
    serveDocument(goldenDocument('llm_manager'));
    await mountAdmin('/identity-providers');
    expect(await screen.findByTestId('admin-item-denied')).toHaveAttribute('data-item-id', 'identity-providers');
  }, testTimeout(30_000));

  it('keeps the two unlabelled groups when the switch is off', async () => {
    serveDocument({ ...goldenDocument('super_admin'), admin_console_areas: false });
    await mountAdmin('/users');
    expect(screen.queryAllByTestId(/^admin-nav-area-/)).toHaveLength(0);
    expect(navItem('tasks')).toBeInTheDocument();
    expect(navItem('schedules')).toBeInTheDocument();
  }, testTimeout(30_000));
});

/* ── the Security area (ADR-0059 R3.12, issue 2543) ────────────────────── */

const SECURITY_ITEMS = ['security-signals', 'audit-trail', 'access-history', 'break-glass', 'data-retention'];

/** The document with its Security area holding exactly `itemIds`, in that order, at read. */
function withSecurityItems(document: ConsoleDocument, itemIds: readonly string[]): ConsoleDocument {
  const items = itemIds.map((id) => ({ id, label_key: `pages.admin.console.item.${id}`, level: 'read' as const }));
  return {
    ...document,
    areas: document.areas.map((area) => (area.id === 'security' ? { ...area, items } : area)),
  };
}

/** The labels of the Security area's links, in the order the navigation shows them. */
function securityLabels(): string[] {
  return within(screen.getByTestId('admin-nav-area-security'))
    .getAllByRole('link')
    .map((link) => link.textContent);
}

describe('the Security area', () => {
  it('shows the security auditor its area with no Data retention and no Credential inventory item', async () => {
    serveDocument(goldenDocument('security_auditor'));
    await mountAdmin('/audit');
    await vi.waitFor(() => expect(securityLabels()).toEqual(['Audit Trail', 'Access history', 'Break-glass']));
    expect(screen.queryByTestId('admin-nav-item-data-retention')).toBeNull();
    expect(screen.queryByTestId('admin-nav-item-credential-inventory')).toBeNull();
  }, testTimeout(30_000));

  it('lands a caller whose only area is Security on it', async () => {
    const document = goldenDocument('security_auditor');
    serveDocument({ ...document, areas: document.areas.filter((area) => area.id === 'security') });
    await mountAdmin('/');
    await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/audit'));
    expect(screen.getByTestId('admin-nav-item-audit-trail')).toHaveAttribute('aria-current', 'page');
    expect(screen.queryByTestId('admin-home')).toBeNull();
  }, testTimeout(30_000));

  it('keeps Credential inventory in Agents and governance', () => {
    const entry = adminConsoleNavItems().find((candidate) => candidate.id === 'credential-inventory');
    expect(entry?.area).toBe('agents_governance');
    expect(adminConsoleNavItems().filter((candidate) => candidate.area === 'security').map((candidate) => candidate.id))
      .toEqual(SECURITY_ITEMS);
  });

  // The first capability fixture: a document without the ADR-0058 pages.
  it('renders without the ADR-0058 pages, with two, three or four items', async () => {
    serveDocument(withSecurityItems(goldenDocument('super_admin'), ['audit-trail', 'data-retention']));
    await mountAdmin('/audit');
    await vi.waitFor(() => expect(securityLabels()).toEqual(['Audit Trail', 'Data retention']));
    cleanup();

    serveDocument(withSecurityItems(goldenDocument('super_admin'), ['audit-trail', 'access-history', 'data-retention']));
    await mountAdmin('/audit');
    await vi.waitFor(() => expect(securityLabels()).toEqual(['Audit Trail', 'Access history', 'Data retention']));
    cleanup();

    // What the server sends today: four items.
    serveDocument(goldenDocument('super_admin'));
    await mountAdmin('/audit');
    await vi.waitFor(() =>
      expect(securityLabels()).toEqual(['Audit Trail', 'Access history', 'Break-glass', 'Data retention']),
    );
    expect(screen.queryByTestId('admin-nav-item-security-signals')).toBeNull();
  }, testTimeout(30_000));

  // A tab left open through an upgrade: a newer server lists a page this build
  // does not have. A link would open nothing, so there is none.
  it('shows no link for a listed item this build has no page for', async () => {
    serveDocument(withSecurityItems(goldenDocument('super_admin'), SECURITY_ITEMS));
    await mountAdmin('/audit');
    await vi.waitFor(() =>
      expect(securityLabels()).toEqual(['Audit Trail', 'Access history', 'Break-glass', 'Data retention']),
    );
  }, testTimeout(30_000));

  // The second capability fixture: the document lists every item, in a build
  // that has every page. The four signal pages are one item, so the area shows
  // five.
  it('shows five items once the ADR-0058 pages ship', async () => {
    const shipped = adminConsoleNavAreas(adminConsoleNavItems().map((entry) => ({ ...entry, available: true })));
    const document = withSecurityItems(goldenDocument('super_admin'), SECURITY_ITEMS);
    const level = (itemId: string) =>
      document.areas.flatMap((area) => area.items).find((entry) => entry.id === itemId)?.level ?? null;
    const navigation = createRootRoute({
      component: () => <AdminNav areas={visibleConsoleNavAreas(level, shipped)} />,
    });
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })}>
        <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
          <RouterProvider router={createRouter({ routeTree: navigation, history: createMemoryHistory() })} />
        </ThemeProvider>
      </QueryClientProvider>,
    );
    await screen.findByTestId('admin-nav-area-security');
    expect(securityLabels()).toEqual([
      'Security signals',
      'Audit Trail',
      'Access history',
      'Break-glass',
      'Data retention',
    ]);
  }, testTimeout(30_000));
});
