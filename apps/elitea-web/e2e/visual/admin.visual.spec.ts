/**
 * Snapshot coverage for the ADMIN SPA (`/console/**`) — issue #229.
 *
 * ## Why this file exists
 *
 * `parity/screenshot-index.json` carried no `/console/*` row, and
 * `scripts/check-visual-coverage.mjs` enforces only routes the index knows
 * about. So the visual gate could not fail for an admin screen — not "did not",
 * *could not*, for any change, ever. #225 added persistent left-hand navigation
 * to all ten admin pages and altered zero snapshots, with both `Visual
 * regression` and `check-visual-coverage` green.
 *
 * That was defensible while `/console/` was served by the separate `admin_ui`
 * SPA. It stopped being defensible when #200 ported ten real admin pages into
 * this app and #223 retired the submodule and pinned the published image at
 * `target: final` (which is `FROM e2e`): the admin SPA this bundle builds is the
 * one that ships.
 *
 * ## The admin shell is NOT the app shell
 *
 * `routes.visual.spec.ts`'s `shellSettled()` waits on a permission-gated sidebar
 * link and the resolved project name, because the main app's sidebar renders
 * SHORTER while `GET /auth/permissions/...` is in flight. The admin nav has no
 * such hazard: the nav renders nothing until the capability document
 * (`GET /console/capabilities`) answers, and then every area it opens at once (R4.9,
 * issue 2623). `adminShellSettled()` waits for an item of the last area, so a
 * shot never catches the nav before the document.
 *
 * What DOES vary is the rail width: `adminNavCollapsed.ts` persists the
 * collapsed flag in `localStorage['el.admin.nav.collapsed']`. Each test builds a
 * fresh context from the storage-state FILE, so nothing leaks between tests
 * here — but `adminShellSettled()` asserts the expanded state anyway rather than
 * assuming it, since a collapsed rail changes the width of every pixel to its
 * right and would look like a page-level regression.
 *
 * ## Landmarks, and how each was proven
 *
 * Same rule as `routes.visual.spec.ts`: a landmark that also renders during load
 * pins a loading state as the reference and then matches forever (#159, #174).
 * Every landmark below was MEASURED with a stall experiment — `page.route` the
 * page's own `**\/api\/v2\/console\/**` (or `**\/elitea_core\/console\/**`) calls
 * into a five-minute stall, load the route, and check whether the locator still
 * becomes visible. Results are recorded per entry.
 *
 * The admin pages need no shell-allowlist carve-out (method note 1 in
 * `routes.visual.spec.ts`), precisely because the nav is not query-driven: there
 * is no shell request to accidentally stall.
 *
 * Four traps this page set found, all recorded because the obvious landmark was
 * wrong in each case:
 *
 *  - Users / Projects / Secrets / App Requests read their tab counts from a
 *    listing whose default is `{platform: 0, system: 0}`-shaped, so the tabs
 *    render `Platform Users (0)` etc. DURING LOAD. A count regex `\(\d+\)`
 *    matches the loading state.
 *  - Their pagers are absent during load and also when every row fits on one
 *    page (`AdminPager`), so a pager says nothing about loading.
 *  - Configuration renders "This deployment publishes no
 *    configuration sections." while `sections` is still `[]` — the empty state
 *    and the loading state are the same string.
 *  - Every one of these pages renders its DataGrid (headers included) with the
 *    stock loading overlay, so `getByRole('grid')`, `getByRole('columnheader')`
 *    and `getByRole('table')` on a DataGrid page are all present during load.
 *    The two `<Table>`-based pages (Roles, Schedules) are different: they have
 *    an explicit textual loading branch and mount no table at all until the
 *    query resolves, which is why `getByRole('table', { name: … })` IS a valid
 *    landmark there and is not one on the DataGrid pages.
 *
 * ## Personal data
 *
 * Admin pages render names and email addresses, and a committed PNG is
 * permanent. Every identity in these baselines comes from
 * `scripts/e2e-stack.sh seed` and is synthetic: `e2e-admin@autotest.local`,
 * `e2e-member@autotest.local`, `e2e-project-owner@autotest.local`,
 * `e2e-project-admin@autotest.local`, and the display names `E2E Admin`,
 * `E2E Member`, `E2E Project Owner`, `E2E Project Admin`. The nav footer shows
 * the signed-in operator, which is the admin persona's own synthetic address.
 * Nothing here is read from a developer's local database — the `@visual`
 * project runs only against the standalone E2E stack, whose Postgres volume is
 * created and seeded by that script.
 */
import { fileURLToPath } from 'node:url';

import { expect, type Locator, type Page } from '@playwright/test';

import { test } from './lib/test';

import { BASE_URL, STORAGE_STATE } from '../../playwright.config';
import { AGENT_PLAN_EXAMPLE, AGENT_PLAN_SLOT_EXAMPLE } from '../fixtures/agentPlanExample';
import { stubAssistantPanel, stubAssistantTurn } from '../fixtures/assistantStub';
import { ELEVATION_REVIEW_EXAMPLE } from '../fixtures/elevationReviewExample';
import { SECURITY_SIGNAL_DETAIL_EXAMPLE, SECURITY_SIGNAL_LIST_EXAMPLE } from '../fixtures/securitySignalListExample';
import { SECURITY_EXPORT_SINKS_EXAMPLE } from '../fixtures/securityExportExample';
import { SECURITY_RESPONSES_EXAMPLE } from '../fixtures/securityResponsesExample';
import { SECURITY_ROUTES_EXAMPLE } from '../fixtures/securityRoutesExample';
import { SECURITY_RULES_EXAMPLE } from '../fixtures/securityRulesExample';
import {
  CLIENT_HEALTH_EXAMPLE,
  SECURITY_SIGNAL_AGGREGATES_EXAMPLE,
  SECURITY_SIGNAL_POSTURE_EXAMPLE,
} from '../fixtures/securitySignalsExample';
import { keepThemeOffTheServer } from '../fixtures/serverTheme';
import { openMuiSelect } from '../fixtures/muiSelect';
import { SNAPSHOT_TOLERANCE, settle, volatileRegions } from './lib/settle';
import { testGuid } from '../../scripts/lib/test-guids.mjs';


/**
 * The admin pages are gated server-side on `administration`-mode permissions
 * that only the admin persona holds (`admin.auth.users`,
 * `models.admin.audit_trail.view`, …). The `visual` project's default
 * storageState is the MEMBER persona, which is refused the user listing
 * outright (journey J33) — so without this every shot below would be a
 * photograph of a 403.
 */
test.use({ storageState: STORAGE_STATE.admin });

/** Volatile regions specific to the admin tables, on top of the shared list. */
function adminVolatileRegions(page: Page): Locator[] {
  return [
    ...volatileRegions(page),
    // `Last login` — `new Date(value).toLocaleString()` in the browser's locale
    // and timezone (`formatDateTime`). The value moves
    // every time a persona authenticates, and `e2e/auth.setup.ts` authenticates
    // both personas at the start of every run, so this cell is different on
    // each execution by construction. Scoped to the cells of the table so the
    // column HEADER stays compared — masking the header would hide the column
    // disappearing.
    page.locator('[data-testid$="-column-value-last_login"]'),
    // `Requested At` on App Requests — same formatter, and the seed stamps the
    // probe rows at seed time, so it is the wall clock of whenever the stack
    // was provisioned.
    page.locator('[data-testid$="-column-value-created_at"]'),
    // `Last run` and `Next run` on Schedules - wall-clock times of the
    // routines elitea-main registers, which move with every start of the stack.
    page.getByTestId('admin-schedules-time'),
    // `Use` on Permission trimming - "too new" until a grant outlives the
    // window, then a use count and a locale date of the last use, all of which
    // follow when the stack seeded its agents and what earlier journeys ran.
    page.getByTestId('permission-trimming-usage'),
    // `When` on the access history, and the elevation steps' times: the wall
    // clock of whenever the stack was seeded.
    page.getByTestId('admin-access-history-time'),
    // The period of the access review export on Access: it defaults to the
    // first day of last month and today, so it moves with the date of the run.
    page.getByTestId('admin-access-review-date'),
  ];
}

/**
 * A mask hides a cell's pixels but not its text's width, and the Schedules
 * table lays its columns out from content: `Last run` reads "never" or a
 * timestamp depending on whether a routine already ran when the screenshot
 * is taken, and every column left of it moved a few pixels between two runs
 * of the same code. Collapsing the masked text's width for the screenshot
 * keeps the layout a function of the headers; the cells stay masked.
 */
const ADMIN_SCREENSHOT_STYLE = fileURLToPath(new URL('./admin-screenshot.css', import.meta.url));

/**
 * The admin shell, settled and pinned.
 *
 * `admin-nav` proves the SPA mounted (the Go handler serves the same
 * `index.html` for every path under the basepath, so a 200 alone proves
 * nothing about the router). The expanded-rail assertion is the load-bearing
 * half: the "Home" nav label is in every work view and rendered only when the rail is expanded,
 * so its visibility is the inverse of the collapsed state, read off the real
 * DOM rather than off `localStorage`.
 */
async function adminShellSettled(page: Page, navLabel = 'Home'): Promise<void> {
  await expect(page.getByTestId('admin-nav')).toBeVisible({ timeout: 20_000 });
  // The link by its exact name, then its visible label: "Audit" is also a part of other labels.
  const link = page.getByRole('navigation', { name: 'Console navigation' }).getByRole('link', { name: navLabel, exact: true });
  await expect(link.getByText(navLabel, { exact: true })).toBeVisible({ timeout: 20_000 });
}

/**
 * No indeterminate `LinearProgress` may be on screen when the shutter opens.
 *
 * Four of these pages show one (`AppRequests`, `Configuration`, `AgentPolicies`,
 * `ServiceDescriptors` unconditionally; `Roles` and `SchedulesTasks` while
 * fetching). It is an ANIMATED bar, so a shot taken mid-animation diffs against
 * itself, and on `SchedulesTasks` it is not inside a fixed-height box — its
 * presence adds ~4px of layout height, which would make the baseline taller
 * than the steady state it is supposed to represent.
 *
 * Asserted separately from the landmark because the two are not the same claim:
 * a landmark says "this page's data arrived", this says "nothing is still in
 * flight". `Features` needs both — its section list and its section VALUES are
 * two queries, and the first resolving is what makes the second start.
 */
async function noProgressBar(page: Page): Promise<void> {
  await expect(page.locator('.MuiLinearProgress-root')).toHaveCount(0, { timeout: 20_000 });
}

interface AdminVisualRoute {
  readonly name: string;
  /** The `parity/screenshot-index.json` route, which for these is also the URL. */
  readonly path: string;
  /** A landmark a loading state cannot render. Measured, never chosen. */
  readonly landmark: (page: Page) => Locator;
  /** The landmark must be in the first screen: the address scrolls to it, and the picture shows it. */
  readonly inView?: boolean;
  /** Also capture a light-scheme variant. Only for a page whose parts no other light picture shows: the byte budget is shared. */
  readonly light?: boolean;
  /** Regions of this page only that move between two runs of the same code. */
  readonly mask?: (page: Page) => Locator[];
  /** Runs before the page opens, to fix data that moves between two runs of the same code. */
  readonly prepare?: (page: Page) => Promise<void>;
}

/**
 * Answers the background jobs with an empty list. The stack polls Inventory
 * sources every minute, so the real list holds one more job, with a new id and
 * time, for each minute the stack has run. The populated table is covered by
 * `journeys/admin/admin.tasks.spec.ts`.
 */
async function serveNoBackgroundJobs(page: Page): Promise<void> {
  await page.route(
    (url) => url.pathname.endsWith('/console/background_jobs/console'),
    (route) => route.fulfill({ json: { rows: [], total: 0, truncated: false } }),
  );
}

function routeMask(page: Page, route: AdminVisualRoute): Locator[] {
  return [...adminVolatileRegions(page), ...(route.mask?.(page) ?? [])];
}

/*
 * Each entry carries an `@covers <route>` annotation naming the
 * `parity/screenshot-index.json` route it claims, verbatim.
 * `scripts/check-visual-coverage.mjs` counts ONLY exact matches — coverage here
 * is DECLARED, never inferred from navigation, because inference over-reported
 * and laundered the gap it existed to expose.
 */
const ADMIN_ROUTES: readonly AdminVisualRoute[] = [
  {
    // @covers /console/
    // Home (ADR-0059 R3.3a, issue 2533): the area cards and the queues. The
    // counts follow the rows other specs leave behind, so they are hidden
    // (`admin-screenshot.css`); the cards and their layout are compared.
    name: 'admin-home',
    path: '/console/',
    landmark: (page) => page.getByTestId('admin-home-view-platform'),
    light: true,
  },
  {
    // @covers /console/users
    name: 'admin-users',
    path: '/console/users',
    // A seeded row's email, scoped to `<main>`. NOT the DataGrid, its column
    // headers or the tab counts: measured, all three render
    // under a sustained stall (`rows=[]` + `loading` still draws the header row
    // and the stock overlay; `counts` defaults to zeros so the tabs read
    // `Platform Users (0)` / `System Users (0)`).
    // The scope matters as well as the locator: the nav footer shows the
    // signed-in operator, who IS `e2e-admin@autotest.local`, so an unscoped
    // `getByText` matches the chrome and resolves during load too.
    // Measured: loaded YES, stalled no.
    landmark: (page) => page.getByRole('main').getByText('e2e-admin@autotest.local'),
    light: true,
  },
  {
    // @covers /console/roles
    name: 'admin-roles',
    path: '/console/roles',
    // The permission matrix table. This page has an explicit textual loading
    // branch — `Loading permissions…` renders while the draft `rows` is
    // `undefined` — and the table is mounted only in the resolved branch, so
    // the two are mutually exclusive by construction.
    // Measured: loaded YES, stalled no (`Loading permissions…` is the inverse:
    // loaded no, stalled YES).
    landmark: (page) => page.getByRole('table', { name: 'Permission matrix' }),
  },
  {
    // @covers /console/access
    name: 'admin-access',
    path: '/console/access',
    // The Administrators tab (R3.9b): a holder row mounts only once both the
    // holders and the role definitions resolved (the loading branch is a
    // progress bar), and the admin persona always holds a role.
    landmark: (page) => page.getByRole('main').getByText('e2e-admin@autotest.local').first(),
    light: true,
  },
  {
    // @covers /console/security/access-history
    name: 'admin-access-history',
    path: '/console/security/access-history',
    // The first read answers with rows or with none; both render only after it.
    // The times are the moment the stack was seeded, so they are masked.
    landmark: (page) => page.getByTestId('access-history-table').or(page.getByTestId('access-history-empty')),
  },
  {
    // @covers /console/identity-providers
    name: 'admin-identity-providers',
    path: '/console/identity-providers',
    // The empty state or the table: both render only after the provider read
    // resolved (`!listQuery.isLoading`). This stack authors no provider.
    landmark: (page) =>
      page.getByTestId('admin-identity-providers-empty').or(page.getByTestId('admin-identity-providers-table')),
  },
  {
    // @covers /console/scim
    name: 'admin-scim',
    path: '/console/scim',
    // The bindings' empty state renders only after their read resolved, and
    // this stack binds no group; the client list's progress bar is waited out
    // by `noProgressBar`.
    landmark: (page) => page.getByTestId('admin-scim-group-bindings-empty'),
  },
  {
    // @covers /console/client-applications
    name: 'admin-client-applications',
    path: '/console/client-applications',
    // The native registry's table or its empty state, both after the read.
    landmark: (page) =>
      page.getByTestId('admin-native-clients-table').or(page.getByTestId('admin-native-clients-empty')),
  },
  {
    // @covers /console/projects
    name: 'admin-projects',
    path: '/console/projects',
    // A seeded project name (`e2e-team-active`, from the admin projects
    // fixture). Same reasoning as Users: this page's DataGrid, tab counts
    // (`Team Projects (0)`) and pagination all render during load.
    // Measured: loaded YES, stalled no.
    landmark: (page) => page.getByText('e2e-team-active'),
    // The first project's id is random on every fresh stack (a GUID); only the
    // id text is masked, the name, owner and status stay compared.
    mask: (page) => [page.getByTestId('admin-project-id')],
  },
  {
    // @covers /console/secrets
    name: 'admin-secrets',
    path: '/console/secrets',
    // A seeded key of the GLOBAL vault (`centry.secrets_data`'s `admin` row —
    // the five chat upload limits). This page has no empty-guard at all: the
    // DataGrid is always mounted, so `No secrets found` is its `noRowsLabel`
    // and the grid itself is present under load.
    //
    // Row ORDER is deterministic and that is checked rather than assumed: Go
    // map iteration is randomised, and `secrets/admin.go`'s `sortByName` exists
    // precisely to stop that reaching the listing.
    // Measured: loaded YES, stalled no.
    landmark: (page) => page.getByText('chat_max_upload_count', { exact: true }),
  },
  {
    // @covers /console/schedules
    name: 'admin-schedules',
    path: '/console/schedules',
    // The schedules table. Like Roles, this page has a textual loading branch
    // (`Loading schedules…`) and mounts no table until the query resolves.
    //
    // The `Last run` and `Next run` cells ARE masked (`adminVolatileRegions`):
    // they hold the wall-clock times of the routines elitea-main registers on
    // start. The E2E stack runs no elitea-scheduler, so only elitea-main's
    // routines are listed.
    // Measured: loaded YES, stalled no.
    landmark: (page) => page.getByRole('table', { name: 'Schedules' }),
  },
  {
    // @covers /console/tasks
    name: 'admin-tasks',
    path: '/console/tasks',
    // The row COUNT, not the table and not the empty text.
    //
    // The list is served empty (`serveNoBackgroundJobs`), so the table is not
    // mounted at all — there is nothing with a table role to wait for.
    // The empty text would be wrong for the opposite reason: it renders only
    // once the query has resolved, but so does `Jobs: 0`, and the count is the
    // one element present in BOTH the empty and the populated screen, so this
    // landmark also works with jobs in the list.
    //
    // No mask: every value on the empty screen is a constant.
    // Measured: loaded YES, stalled no.
    prepare: serveNoBackgroundJobs,
    landmark: (page) => page.getByTestId('admin-tasks-count'),
  },
  {
    // @covers /console/kill-switch
    name: 'admin-kill-switch',
    path: '/console/kill-switch',
    // The suspensions table, which is mounted on the empty screen too (its
    // empty row says every run is admitted). The E2E stack seeds no
    // suspension and the daily self-test resumes its own, so the reference is
    // the empty state. A populated screen would need `Suspended` masked.
    landmark: (page) => page.getByTestId('kill-switch-table'),
  },
  {
    // @covers /console/app-requests
    name: 'admin-app-requests',
    path: '/console/app-requests',
    // The seeded pending request's description. The `No app requests` empty
    // state is guarded by `!isLoading` and so would also do — but the seed
    // plants two pending rows, so the populated branch is what this stack
    // actually renders and an empty-state landmark would never resolve.
    // Measured: loaded YES, stalled no.
    landmark: (page) => page.getByText('E2E probe: please enable this catalogue entry.').first(),
    // The Project column names the project; a request of the first project (a
    // random GUID per stack) may show its short id until the list answers.
    mask: (page) => [page.getByTestId('project-ref')],
  },
  {
    // @covers /console/configuration
    name: 'admin-configuration',
    path: '/console/configuration',
    // The Banner section's switch (#4788): the list opens on Banner, the first of the settings
    // people use often. The switch renders only once the section's values have loaded, so it
    // cannot be mistaken for a loading state. The Save bar is not here: it shows with a change.
    landmark: (page) => page.getByRole('switch', { name: 'Show banner' }),
    light: true,
  },
  {
    // @covers /console/features
    name: 'admin-features',
    path: '/console/features',
    // Features is merged into Configuration (#4201): the address redirects, so
    // this shot is Configuration reached through it, kept the way `/roles` keeps
    // its shot. The form's Save bar renders only once the first section's
    // values have loaded, as in `admin-configuration`.
    landmark: (page) => page.getByRole('switch', { name: 'Show banner' }),
  },
  {
    // @covers /console/agent-policies
    name: 'admin-agent-policies',
    path: '/console/agent-policies',
    // The Run Caps maximum-run-time field, first section of the first group.
    // It mounts only once the section list AND that section's values have
    // resolved (until then the block reads `Loading configuration…`), so the
    // loading state cannot render it. NOT a group heading or a Save button:
    // both render as soon as the section list resolves.
    landmark: (page) => page.getByRole('spinbutton', { name: 'Longest run' }),
  },
  {
    // @covers /console/agent-policies
    name: 'admin-agent-policies-approvals',
    path: '/console/agent-policies?tab=approvals',
    // The categories of the approval policy are checkboxes, not text (#4788).
    landmark: (page) => page.getByRole('checkbox', { name: 'Payment' }).first(),
  },
  {
    // @covers /console/models/circuit-breaker
    name: 'admin-circuit-breaker',
    path: '/console/models/circuit-breaker',
    // The circuit breaker is one table of rules by risk tier, under Limits (#4788).
    landmark: (page) => page.getByRole('table', { name: 'Limits by risk tier' }),
    inView: true,
  },
  {
    // @covers /console/access
    name: 'admin-access-settings',
    path: '/console/access?tab=settings',
    // The Settings tab of Access (#4788): the session policy form, which renders once the
    // section's values loaded.
    landmark: (page) => page.getByTestId('admin-section-session_policy').getByRole('spinbutton', { name: 'Idle limit' }),
  },
  {
    // @covers /console/toolkits/settings
    name: 'admin-toolkits-settings',
    path: '/console/toolkits/settings',
    // The MCP switch of the Settings tab of Toolkits: it renders once the
    // section's values have loaded.
    landmark: (page) => page.getByRole('switch', { name: 'Enable MCP' }),
  },
  {
    // @covers /console/security/signals/settings
    name: 'admin-security-signal-settings',
    path: '/console/security/signals/settings',
    landmark: (page) => page.getByRole('checkbox', { name: 'Platform' }),
  },
  {
    // @covers /console/governance
    name: 'admin-governance',
    path: '/console/governance',
    // The seeded `budget_alert` row's name cell.
    //
    // NOT the DataGrid's no-rows label, which was the first choice and was
    // wrong: this stack seeds one governance row (the #322 platform soft-alert
    // config), so that label never renders and the landmark could not resolve.
    // NOT the propagation Alert either — it states a property of the GATEWAY,
    // not of the query, so it is present in the loading frame too and would
    // pin a loading state as the reference (#159, #174).
    //
    // A cell of a seeded row is the one thing here that proves the list query
    // RESOLVED. Measured: loaded YES, stalled no.
    landmark: (page) => page.getByRole('cell', { name: 'global', exact: true }),
  },
  {
    // @covers /console/branding
    name: 'admin-branding',
    path: '/console/branding',
    // The product-name input. The page renders its FORM only once the
    // settings query resolved (`state.isLoaded`); during load it shows the
    // heading, the subtitle and a LinearProgress and nothing else, so no
    // field can be mistaken for a loading state. The two preview surfaces
    // are gated the same way and would do as well; the input is the smaller
    // locator. NOT measured with the stall experiment the entries above
    // record (this change ran without the E2E stack); the claim rests on the
    // `isLoaded` gate in Branding.tsx, which unmounts the whole form until
    // the query resolves.
    landmark: (page) => page.getByRole('textbox', { name: 'Product name' }),
  },
  {
    // @covers /console/email
    name: 'admin-email',
    path: '/console/email',
    // The SMTP host input. The page renders its form only once the settings
    // query resolved (`AdminEmailEditor` returns a bare `LinearProgress` while
    // `state.isLoading` or the draft has not been seeded), so no field here can
    // be mistaken for a loading state.
    //
    // NOT the "not configured" Alert: this stack configures no relay, so that
    // Alert is the honest reference — but it is also the sentence the server
    // gives, and the point of a landmark is to prove the QUERY resolved. The
    // Alert renders from `state.data`, so it would do; the input is the
    // smaller locator and matches what the Branding entry above uses.
    landmark: (page) => page.getByRole('textbox', { name: 'SMTP host' }),
  },
  {
    // @covers /console/ai-instructions
    name: 'admin-ai-instructions',
    path: '/console/ai-instructions',
    // The instructions table: it renders its rows only once the type schema
    // resolved (the keys come from it), so a row is not a loading state.
    landmark: (page) => page.getByTestId('platform-texts-edit-code_assistant'),
    light: true,
  },
  {
    // @covers /console/budgets
    name: 'admin-budgets',
    path: '/console/budgets',
    // The "Team (N)" tab. Its label carries the per-type COUNT the list query
    // returns, so the tab text settles only once that query resolved; the
    // bare "All" tab renders before any data and would prove nothing. The
    // E2E gateway holds no NATS counter, so the enforcement-off banner above
    // the table is the honest default state of this shot, not an edge case.
    landmark: (page) => page.getByRole('tab', { name: /^Team \(\d+\)$/ }),
  },
  /*
   * Models and spend (ADR-0059 R3.5a, issue 2535; baselines R3.5b, issue
   * 2536): the seven tabs of the LLM gateway editor as pages, in both
   * schemes. Each landmark renders only once its panel's read resolved,
   * with either answer a fresh stack can give (a table or its empty text).
   */
  {
    // @covers /console/models/providers
    name: 'admin-llm-providers',
    path: '/console/models/providers',
    landmark: (page) => page.getByTestId('llm-providers-table').or(page.getByTestId('llm-providers-empty')),
  },
  {
    // @covers /console/models/pricing
    name: 'admin-llm-models-pricing',
    path: '/console/models/pricing',
    landmark: (page) => page.getByTestId('llm-proxy-models-table').or(page.getByTestId('llm-proxy-models-empty')),
    light: true,
  },
  {
    // @covers /console/models/tool-prices
    name: 'admin-llm-tool-prices',
    path: '/console/models/tool-prices',
    landmark: (page) => page.getByTestId('metered-prices').or(page.getByTestId('metered-prices-empty')),
  },
  {
    // @covers /console/models/web-providers
    name: 'admin-web-providers',
    path: '/console/models/web-providers',
    // The rows of the table and, below it, the form of the search and fetch limits (#4788).
    landmark: (page) =>
      page.getByTestId('admin-web-providers-page').filter({ has: page.getByTestId('web-provider-row-tavily') }).getByRole('switch', { name: 'Allow direct fetch' }),
  },
  {
    // @covers /console/models/usage
    name: 'admin-llm-usage',
    path: '/console/models/usage',
    landmark: (page) => page.getByTestId('llm-proxy-usage-totals'),
    light: true,
  },
  {
    // @covers /console/models/status
    name: 'admin-llm-status',
    path: '/console/models/status',
    // The loaded snapshot, or the gateway's own answer that it is not there.
    // The snapshot's times are masked (`mask`).
    landmark: (page) =>
      page
        .getByRole('main')
        .getByText(/^Snapshot loaded /)
        .or(page.getByTestId('llm-proxy-status-unreachable'))
        .or(page.getByTestId('llm-proxy-status-disabled')),
    mask: (page) => [page.getByRole('main').getByText(/^Snapshot loaded /), page.getByTestId('llm-proxy-status-stale')],
    light: true,
  },
  {
    // @covers /console/models/logs
    name: 'admin-llm-logs',
    path: '/console/models/logs',
    landmark: (page) => page.getByTestId('llm-logs-table').or(page.getByTestId('llm-logs-empty')),
    light: true,
  },
  {
    // @covers /console/budgets/alerts
    name: 'admin-budget-alerts',
    path: '/console/budgets/alerts',
    // The save control renders with the loaded settings only.
    landmark: (page) => page.getByTestId('llm-proxy-alerts-save'),
    light: true,
  },
  {
    // @covers /console/service-descriptors
    name: 'admin-service-descriptors',
    path: '/console/service-descriptors',
    // The GRID, which this page renders only on `query.isSuccess` — during
    // load it shows its title and a `LinearProgress` and nothing else, so the
    // grid cannot be mistaken for a loading state.
    //
    // It used to be the 501 Alert. The admission plane replaced that refusal
    // with a real listing (migration 0107), so the Alert no longer renders and
    // a landmark still waiting for it fails against a page that is working —
    // which is what turned this spec red rather than any pixel changing.
    //
    // THE SECOND DATA ROW, and not the grid alone. The grid was enough while
    // this stack registered nothing, because "grid present" and "grid final"
    // were the same state. They no longer are: `scripts/e2e-stack.sh seed`
    // restarts elitea-main after writing its project rows, so the Inventory
    // and DeepWiki facades' boot-time registrars file an origin and an
    // inactive revision each, and the reference is now a listing with two
    // rows in it. Both are filed from goroutines started at boot, so a shot
    // taken on the grid alone could catch the page one registration early and
    // record whichever half had landed.
    //
    // Row 0 is the column header (`rowgroup > row` in the accessibility tree),
    // so `nth(2)` is the SECOND registered provider. Waiting for it waits for
    // the whole listing without naming a provider — the names come from the
    // providers' own descriptors ("wikis", not "deepwiki") and are theirs to
    // change.
    //
    // Not the empty-state text: the DataGrid's `noRowsLabel` renders for an
    // empty list AND is what an unmounted-rows state would show. On this stack
    // it is now also the WRONG reference — a page that says "nothing is
    // registered" here would mean the admission plane never heard from the
    // facades this deployment composes.
    landmark: (page) =>
      page.getByRole('table', { name: 'Registered service descriptors' }).getByRole('row').nth(2),
  },
  {
    // @covers /console/toolkits
    name: 'admin-toolkit-types',
    path: '/console/toolkits',
    // The GRID, which this page renders only on `query.isSuccess` - during load
    // it shows its title, its intro paragraph and a `LinearProgress`, so the
    // grid cannot be mistaken for a loading state. The filter row renders in
    // the same branch, so waiting on the grid also waits on it.
    //
    // Not the empty-state text: the DataGrid's `noRowsLabel` renders for an
    // empty list AND for a page whose rows have not mounted, while the grid
    // itself is present only after the listing resolved. This stack records no
    // policy rows, so the reference is every served type at its DEFAULT - which
    // is the state a fresh install has, and the one the absence rule protects.
    // Measured: loaded YES, stalled no.
    landmark: (page) =>
      page.getByRole('table', { name: 'Toolkit types this platform can serve' }),
  },
  {
    // @covers /console/connector-requests
    name: 'admin-connector-requests',
    path: '/console/connector-requests',
    // The on-ramp count: it renders only once the connector inventory query
    // resolved (`missing !== undefined`), while the request list's own fetch
    // shows a LinearProgress that `noProgressBar` waits out. The table head
    // and the empty row are no landmark - the head renders under load.
    // The stack seeds no connector request, so the reference is the empty
    // submitted queue; the count follows the seeded toolkits, which are fixed.
    landmark: (page) => page.getByTestId('connector-inventory-count'),
  },
  {
    // @covers /console/delegation-review
    name: 'admin-delegation-review',
    path: '/console/delegation-review',
    // The scan button: it renders on the first paint of the page body, and the
    // summary and the table that follow it are HIDDEN for the screenshot
    // (`admin-screenshot.css`): their counts and their heights follow whatever
    // agents the other journeys have attached at that moment, so only the
    // title, the subtitle and the scan row are compared.
    landmark: (page) => page.getByTestId('delegation-review-scan'),
  },
  {
    // @covers /console/permission-trimming
    name: 'admin-permission-trimming',
    path: '/console/permission-trimming',
    // The table or its empty text: `PermissionTrimmingTable` mounts only when
    // the report resolved, and renders one of the two. The `Use` cells are
    // masked (`adminVolatileRegions`).
    landmark: (page) =>
      page.getByTestId('permission-trimming-table').or(page.getByTestId('permission-trimming-empty')),
  },
  {
    // @covers /console/security/break-glass
    name: 'admin-break-glass',
    path: '/console/security/break-glass',
    // The request form (ADR-0059 R3.10a, issue 2541). The admin persona may
    // ask and asks for nothing, so its own half is the form, which renders
    // only once `GET .../elevations/mine` resolved. The approval queue below
    // it lists what the persona journeys leave waiting at that moment, so it
    // is masked.
    landmark: (page) => page.getByTestId('break-glass-request-form'),
    // The records below the form (R3.11: the reviews, the revert list and
    // the history) list what the journeys left behind as well.
    mask: (page) => [page.getByTestId('break-glass-queue'), page.getByTestId('break-glass-records')],
  },
];

for (const route of ADMIN_ROUTES) {
  test(`@visual ${route.name}`, async ({ page }) => {
    await route.prepare?.(page);
    await page.goto(BASE_URL + route.path, { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    await expect(route.landmark(page).first()).toBeVisible({ timeout: 20_000 });
    if (route.inView === true) await expect(route.landmark(page).first()).toBeInViewport({ timeout: 10_000 });
    await noProgressBar(page);
    await settle(page);

    await expect(page).toHaveScreenshot(`${route.name}.png`, {
      fullPage: false,
      mask: routeMask(page, route),
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/**
 * Puts the console in the light scheme the way a user does now: through the
 * stored theme preference. The console has no theme control of its own; it
 * follows the choice made in the app (`AdminNavFooter.tsx`'s header), read
 * from `el-mode` on this shared origin (`shared/brand/constants.ts`'s
 * `modeStorageKey`) and from the server copy, which `keepThemeOffTheServer`
 * answers as "never chosen" so the stored local choice stands.
 *
 * Writing the stored preference is not faking the attribute: it is the input
 * the console reads, and the poll below proves the console applied it.
 *
 * `data-el-scheme` (`shared/brand/constants.ts`'s `COLOR_SCHEME_ATTRIBUTE`) is
 * what MUI's `colorSchemeSelector` resolves against, so polling it is polling
 * the thing the stylesheet keys off.
 */
async function useLightScheme(page: Page, navLabel?: string): Promise<void> {
  await keepThemeOffTheServer(page);
  await page.evaluate(() => window.localStorage.setItem('el-mode', 'light'));
  await page.reload({ waitUntil: 'domcontentloaded' });
  await adminShellSettled(page, navLabel);
  await expect
    .poll(() => page.evaluate(() => document.documentElement.getAttribute('data-el-scheme')), {
      timeout: 10_000,
    })
    .toBe('light');
}

/*
 * Light-scheme variants — two, not nine, and the choice is deliberate.
 *
 * PNGs do not delta-compress, so every baseline costs its full size in history
 * forever (see the budget tripwire in scripts/check-visual-coverage.mjs). Nine
 * more light shots would roughly double this file's contribution for a second
 * copy of the same three widgets. The admin surface is built from exactly two
 * kinds of screen, and one of each is covered here:
 *
 *   admin-users          the DataGrid pages — grid chrome, tabs, status chips,
 *                        pagination, the nav rail beside them
 *   admin-configuration  the section-list pages — nav List, secondary labels,
 *                        and an `Alert severity="info"`, whose light palette is
 *                        a different accent hue entirely (the index's
 *                        `accentHue` finding: magenta/lavender against dark's
 *                        cyan/teal)
 *
 * Roles' `<Table>`, Schedules' switches and the Features form are NOT covered
 * in light. That is a real gap and it is stated rather than implied.
 */
for (const route of ADMIN_ROUTES.filter((r) => r.light)) {
  test(`@visual ${route.name}-light`, async ({ page }) => {
    await page.goto(BASE_URL + route.path, { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    await useLightScheme(page);
    await expect(route.landmark(page).first()).toBeVisible({ timeout: 20_000 });
    if (route.inView === true) await expect(route.landmark(page).first()).toBeInViewport({ timeout: 10_000 });
    // Re-asserted after the landmark rather than only after the click: a
    // re-render that reset the scheme would otherwise produce a second dark
    // baseline under a light name, and it would look correct.
    expect(await page.evaluate(() => document.documentElement.getAttribute('data-el-scheme'))).toBe(
      'light',
    );
    await noProgressBar(page);
    await settle(page);

    await expect(page).toHaveScreenshot(`${route.name}-light.png`, {
      fullPage: false,
      mask: routeMask(page, route),
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * The console's chrome (PR 1553): the shared account menu at the nav's foot,
 * which replaced the console's own theme switcher, and the nav at a short
 * window, where its links scroll between the fixed header and the footer.
 * Both on the Users page, whose landmark is already measured above.
 */
async function openUsers(page: Page): Promise<void> {
  await page.goto(BASE_URL + '/console/users', { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await expect(page.getByRole('main').getByText('e2e-admin@autotest.local').first()).toBeVisible({ timeout: 20_000 });
  await noProgressBar(page);
}

async function shootAdmin(page: Page, name: string, moreMasks: Locator[] = []): Promise<void> {
  await settle(page);
  await expect(page).toHaveScreenshot(`${name}.png`, {
    fullPage: false,
    mask: [...adminVolatileRegions(page), ...moreMasks],
    stylePath: ADMIN_SCREENSHOT_STYLE,
    ...SNAPSHOT_TOLERANCE,
  });
}

test('@visual admin-account-menu', async ({ page }) => {
  await openUsers(page);
  await page.getByTestId('admin-nav-user-button').click();
  const menu = page.getByRole('menu', { name: 'Account menu' });
  await expect(menu).toBeVisible({ timeout: 10_000 });
  await expect(menu.getByRole('menuitem', { name: 'Back to Elitea' })).toBeVisible();
  await expect(menu.getByTestId('account-menu-version')).toBeVisible();
  await shootAdmin(page, 'admin-account-menu');
});

/*
 * The command palette (issue 4202), open over the Users page. "audit" is
 * answered by every group: a page, a tab, a setting, the seeded auditor and
 * their personal project. The name of that project holds a random id, so its
 * row is masked. The status line holds the count once the lists have answered,
 * which is what the shot waits for.
 */
test('@visual admin-command-palette', async ({ page }) => {
  await openUsers(page);
  await page.getByTestId('admin-nav-search').click();
  const dialog = page.getByRole('dialog', { name: 'Search the console' });
  await expect(dialog).toBeVisible({ timeout: 10_000 });
  await dialog.getByTestId('admin-palette-input').fill('audit');
  await expect(dialog.getByTestId('admin-palette-results').getByRole('option', { name: /Access history/ })).toBeVisible();
  await expect(dialog.getByTestId('admin-palette-status')).toHaveText(/^\d+ results?$/, { timeout: 15_000 });
  const personalProject = dialog.getByRole('option', { name: /project_user_/ });
  await expect(personalProject).toHaveCount(1);
  await shootAdmin(page, 'admin-command-palette', [personalProject]);
});

/*
 * Break-glass (ADR-0059 R3.10a/R3.10b, issues 2541 and 2617): the page of one
 * request, as the request e-mail links it, and the banner of an elevated
 * session in both schemes.
 */
test('@visual admin-break-glass-request', async ({ page }) => {
  // @covers /console/break-glass/requests/$requestId
  // An id no request has: the page says the request no longer waits. A
  // waiting request would put a person, a reason and a time left on the
  // screen, which follow the journeys that ran before.
  await page.goto(BASE_URL + '/console/break-glass/requests/00000000-0000-7000-8000-000000000000', {
    waitUntil: 'domcontentloaded',
  });
  await adminShellSettled(page);
  await expect(page.getByTestId('break-glass-request-gone')).toBeVisible({ timeout: 20_000 });
  await noProgressBar(page);
  await shootAdmin(page, 'admin-break-glass-request');
});

/**
 * Serves the console document of this session with an elevation added, so
 * the banner shows without a second person, a fresh sign-in and a real
 * elevation of the shared admin persona. The banner reads nothing else.
 */
async function serveElevatedDocument(page: Page): Promise<void> {
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/capabilities'),
    async (route) => {
      const response = await route.fetch();
      const document = (await response.json()) as Record<string, unknown>;
      const now = Date.now();
      await route.fulfill({
        response,
        json: {
          ...document,
          elevation: {
            id: '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a',
            level: 'admin',
            expires_at: new Date(now + 30 * 60_000).toISOString(),
            server_time: new Date(now).toISOString(),
          },
        },
      });
    },
  );
}

for (const scheme of ['dark', 'light'] as const) {
  test(`@visual admin-break-glass-banner${scheme === 'light' ? '-light' : ''}`, async ({ page }) => {
    // The time left is the expiry less the server time, both in the served
    // document, counted on the browser's clock from the moment it arrived.
    // A fixed browser clock keeps it at exactly 30 minutes ("30 min 00 s")
    // however long the shot takes, so the sentence is compared, not masked:
    // a mask over a sentence whose width moves with the seconds moved with it.
    await page.clock.setFixedTime(new Date());
    await serveElevatedDocument(page);
    await page.goto(BASE_URL + '/console/security/break-glass', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    if (scheme === 'light') await useLightScheme(page);
    const banner = page.getByTestId('break-glass-banner');
    await expect(banner).toHaveAttribute('data-state', 'active', { timeout: 20_000 });
    await expect(page.getByTestId('break-glass-banner-text')).toContainText('30 min 00 s');
    await expect(page.getByTestId('break-glass-request-form')).toBeVisible({ timeout: 20_000 });
    await noProgressBar(page);
    await settle(page);
    await expect(page).toHaveScreenshot(`admin-break-glass-banner${scheme === 'light' ? '-light' : ''}.png`, {
      fullPage: false,
      // The queue and the records follow what the journeys leave behind.
      mask: [...adminVolatileRegions(page), page.getByTestId('break-glass-queue'), page.getByTestId('break-glass-records')],
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * The review after use (ADR-0059 R3.11, issue 2542): one review, served from
 * the `v2.yaml` example of `getElevationReview` so the elevation, its
 * changes, its grant and its reviewers are the same on every run; the ledger
 * of the e2e stack follows the journeys that ran before.
 */
const REVIEW_EXAMPLE_ID = ELEVATION_REVIEW_EXAMPLE.elevation.id;

test('@visual admin-break-glass-review', async ({ page }) => {
  // @covers /console/break-glass/reviews/$elevationId
  const review = ELEVATION_REVIEW_EXAMPLE;
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/access/elevations/${REVIEW_EXAMPLE_ID}/review`),
    (route) => route.fulfill({ json: review }),
  );
  await page.goto(BASE_URL + `/console/break-glass/reviews/${REVIEW_EXAMPLE_ID}`, { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await expect(page.getByTestId('break-glass-review-changes')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('break-glass-review-form')).toBeVisible();
  await noProgressBar(page);
  await shootAdmin(page, 'admin-break-glass-review');
});

/*
 * The pages of a person's own agent plan (issues 3821 and 3824), served from the
 * `v2.yaml` examples: a stored plan expires after 30 minutes, and no tool of this
 * release makes one that needs a secret.
 */
test('@visual admin-agent-plan', async ({ page }) => {
  // @covers /console/plans/$planId
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/plans/${AGENT_PLAN_EXAMPLE.id}`),
    (route) => route.fulfill({ json: AGENT_PLAN_EXAMPLE }),
  );
  await page.goto(BASE_URL + `/console/plans/${AGENT_PLAN_EXAMPLE.id}`, { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await expect(page.getByTestId('agent-plan-changes')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('agent-plan-decide')).toBeVisible();
  await noProgressBar(page);
  await shootAdmin(page, 'admin-agent-plan');
});

test('@visual admin-agent-plan-slot', async ({ page }) => {
  // @covers /console/plans/$planId/slots/$step
  const path = `plans/${AGENT_PLAN_SLOT_EXAMPLE.plan_id}/slots/${String(AGENT_PLAN_SLOT_EXAMPLE.slot.step)}`;
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/${path}`),
    (route) => route.fulfill({ json: AGENT_PLAN_SLOT_EXAMPLE }),
  );
  await page.goto(BASE_URL + `/console/${path}`, { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await expect(page.getByTestId('agent-slot-value')).toBeVisible({ timeout: 20_000 });
  await noProgressBar(page);
  await shootAdmin(page, 'admin-agent-plan-slot');
});

/*
 * Security signals › Overview (ADR-0058 E5.3, issue 2405), in both schemes:
 * the counts, the chart, the top lists, the posture card and the Client
 * health card (E9.12), served from the `v2.yaml` examples of the aggregates,
 * posture and client health routes, so the numbers and
 * the bucket axis (the example's own range) are the same on every run; the
 * stack's ledger follows the journeys that ran before. The access entries are
 * the stack's own access posture (the persona holds access_read), which the
 * journeys change, so that section is masked.
 */
async function serveSecuritySignalExamples(page: Page): Promise<void> {
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals/aggregates'),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_AGGREGATES_EXAMPLE }),
  );
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals/posture'),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_POSTURE_EXAMPLE }),
  );
  // The Client health card (ADR-0058 E9.12): the stack's window follows the
  // reports of the journeys that ran before.
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals/client_health'),
    (route) => route.fulfill({ json: CLIENT_HEALTH_EXAMPLE }),
  );
}

for (const scheme of ['dark', 'light'] as const) {
  test(`@visual admin-security-signals${scheme === 'light' ? '-light' : ''}`, async ({ page }) => {
    // @covers /console/security/signals
    // @covers /console/security/signals/
    await serveSecuritySignalExamples(page);
    await page.goto(BASE_URL + '/console/security/signals', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    if (scheme === 'light') await useLightScheme(page);
    // Both render only after their read answered (the loading state is a bar).
    await expect(page.getByTestId('security-count-open-high')).toHaveAttribute('data-count', '4', { timeout: 20_000 });
    await expect(page.getByTestId('security-posture-entries')).toBeVisible({ timeout: 20_000 });
    await noProgressBar(page);
    await settle(page);
    const name = `admin-security-signals${scheme === 'light' ? '-light' : ''}`;
    await expect(page).toHaveScreenshot(`${name}.png`, {
      fullPage: false,
      mask: [...adminVolatileRegions(page), page.getByTestId('security-posture-access')],
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * Security signals › Overview › Client health (ADR-0058 E9.12, issue 2704),
 * in both schemes: the card sits below the posture card, out of the
 * viewport of the Overview shot, so it has a shot of its own, scrolled into
 * view. Served from the `v2.yaml` example of the client health route
 * (`../fixtures/securitySignalsExample`): the counts per kind with each
 * empty-state reason, the 24-hour sparkline, the top errors and the
 * versions. The window's oldest and newest times are the example's own.
 */
for (const scheme of ['dark', 'light'] as const) {
  test(`@visual admin-security-client-health${scheme === 'light' ? '-light' : ''}`, async ({ page }) => {
    // @covers /console/security/signals/
    await serveSecuritySignalExamples(page);
    await page.goto(BASE_URL + '/console/security/signals', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    if (scheme === 'light') await useLightScheme(page);
    const card = page.getByTestId('client-health-card');
    await expect(card.getByTestId('client-health-kind-web')).toHaveAttribute('data-count', '5', { timeout: 20_000 });
    await expect(card.getByTestId('client-health-sparkline')).toBeVisible();
    await card.scrollIntoViewIfNeeded();
    await noProgressBar(page);
    await settle(page);
    const name = `admin-security-client-health${scheme === 'light' ? '-light' : ''}`;
    await expect(page).toHaveScreenshot(`${name}.png`, {
      fullPage: false,
      mask: [...adminVolatileRegions(page), page.getByTestId('security-posture-access')],
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * Security signals › Signals (ADR-0058 E5.4a, issue 2406), in both schemes:
 * the list, and the drawer of the derived signal (its contributing signals),
 * served from the `v2.yaml` examples of the list and detail routes, so the
 * rows are the same on every run; the stack's ledger follows the journeys.
 * The drawer is opened from a row of the list.
 */
async function serveSecuritySignalList(page: Page): Promise<void> {
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals'),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_LIST_EXAMPLE }),
  );
  await page.route(
    (url) => /\/api\/v2\/console\/security_signals\/[0-9a-f-]{36}$/.test(url.pathname),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_DETAIL_EXAMPLE }),
  );
}

for (const scheme of ['dark', 'light'] as const) {
  const suffix = scheme === 'light' ? '-light' : '';
  test(`@visual admin-security-signals-list${suffix}`, async ({ page }) => {
    // @covers /console/security/signals/list
    await serveSecuritySignalList(page);
    await page.goto(BASE_URL + '/console/security/signals/list', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    if (scheme === 'light') await useLightScheme(page);
    await expect(page.getByTestId('security-signals-table')).toBeVisible({ timeout: 20_000 });
    await noProgressBar(page);
    await settle(page);
    await expect(page).toHaveScreenshot(`admin-security-signals-list${suffix}.png`, {
      fullPage: false,
      mask: adminVolatileRegions(page),
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });

  test(`@visual admin-security-signal-drawer${suffix}`, async ({ page }) => {
    // @covers /console/security/signals/$signalId
    // The shell is settled on the list first: the modal drawer hides the
    // rest of the page from the accessibility tree, so with it already open
    // the navigation the shell check reads is not there. Then the drawer
    // opens as a user opens it, from a row (the `?signal=` address the
    // notification route redirects to); the detail route answers the
    // derived example for any signal id.
    await serveSecuritySignalList(page);
    await page.goto(BASE_URL + '/console/security/signals/list', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    if (scheme === 'light') await useLightScheme(page);
    await page.getByTestId(`security-signal-row-${SECURITY_SIGNAL_LIST_EXAMPLE.signals[0]!.signal_id}`).click({ timeout: 20_000 });
    await expect(page.getByTestId('security-signal-contributing')).toBeVisible({ timeout: 20_000 });
    await noProgressBar(page);
    await settle(page);
    await expect(page).toHaveScreenshot(`admin-security-signal-drawer${suffix}.png`, {
      fullPage: false,
      mask: adminVolatileRegions(page),
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * The signal drawer's run evidence and triage (ADR-0058 E5.4b, issue 2669;
 * E5.5b, issue 2670): a signal whose locator names a step
 * and whose detail carries an evidence reference (minted for a caller who
 * reads evidence), opened by the administrator, who is no member of its
 * project, so the link asks for a reason first; and the triage form and the
 * three actions under it. Served from the `v2.yaml` detail example with the
 * step reference set, so the drawer is the same on every run.
 */
const EVIDENCE_SIGNAL = {
  ...SECURITY_SIGNAL_DETAIL_EXAMPLE,
  derived: false,
  contributing_signal_ids: [],
  correlation: { ...SECURITY_SIGNAL_DETAIL_EXAMPLE.correlation, execution_id: 'exec-1' },
  target: { type: 'application', id: '00000031-0000-4000-8001-000000000000' },
  signal: {
    ...SECURITY_SIGNAL_DETAIL_EXAMPLE.signal,
    locator: { step_ref: '0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c:inputs' },
    evidence: { ref: 'cmVmZXJlbmNl.c2lnbmF0dXJl' },
  },
};

test('@visual admin-security-signal-triage', async ({ page }) => {
  // @covers /console/security/signals/$signalId
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals'),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_LIST_EXAMPLE }),
  );
  await page.route(
    (url) => /\/api\/v2\/console\/security_signals\/[0-9a-f-]{36}$/.test(url.pathname),
    (route) => route.fulfill({ json: EVIDENCE_SIGNAL }),
  );
  // Not a member of the signal's project: the central read, behind a reason.
  await page.route(
    (url) => url.pathname.includes('/api/v2/auth/permissions/prompt_lib/'),
    (route) => route.fulfill({ json: [] }),
  );
  await page.goto(BASE_URL + '/console/security/signals/list', { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await page.getByTestId(`security-signal-row-${SECURITY_SIGNAL_LIST_EXAMPLE.signals[0]!.signal_id}`).click({ timeout: 20_000 });
  await expect(page.getByTestId('security-signal-evidence-open')).toBeVisible({ timeout: 20_000 });
  await page.getByTestId('security-signal-triage-panel').scrollIntoViewIfNeeded();
  await noProgressBar(page);
  await settle(page);
  await expect(page).toHaveScreenshot('admin-security-signal-triage.png', {
    fullPage: false,
    mask: adminVolatileRegions(page),
    stylePath: ADMIN_SCREENSHOT_STYLE,
    ...SNAPSHOT_TOLERANCE,
  });
});

/*
 * Security signals › Rules (ADR-0058 E5.13c, issue 2675):
 * the membership spread rule on its defaults and a tuned prompt-attack rule
 * with its last fire, served from the `v2.yaml` rule examples
 * (`../fixtures/securityRulesExample`), and under them the notification
 * routes (E5.6d, issue 2673) with the default route
 * (`../fixtures/securityRoutesExample`). The global administrator's document
 * holds `security_signals_manage`, so the tab is the writer's view.
 */
test('@visual admin-security-rules', async ({ page }) => {
  // @covers /console/security/signals/rules
  await serveSecuritySignalExamples(page);
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signal_rules'),
    (route) => route.fulfill({ json: SECURITY_RULES_EXAMPLE }),
  );
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signal_routes'),
    (route) => route.fulfill({ json: SECURITY_ROUTES_EXAMPLE }),
  );
  await page.goto(BASE_URL + '/console/security/signals/rules', { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await expect(page.getByTestId('security-rule-row-derived.repeated_prompt_attack')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('security-rule-row-derived.admin_membership_spread')).toBeVisible();
  await expect(page.getByTestId(`security-route-row-${SECURITY_ROUTES_EXAMPLE.routes[0]!.id}`)).toBeVisible({ timeout: 20_000 });
  await noProgressBar(page);
  await settle(page);
  const name = 'admin-security-rules';
  await expect(page).toHaveScreenshot(`${name}.png`, {
    fullPage: false,
    // The last-fire time is in the viewer's locale and time zone.
    mask: [...adminVolatileRegions(page), page.getByTestId('security-rule-fired')],
    stylePath: ADMIN_SCREENSHOT_STYLE,
    ...SNAPSHOT_TOLERANCE,
  });
});

/*
 * Security signals › Responses (ADR-0058 E5.14c, issue 2677), in both
 * schemes: one active throttle a rule started, served from the `v2.yaml`
 * response list example (`../fixtures/securityResponsesExample`). The times
 * are the example's own, shown in the viewer's locale, so they are masked.
 */
for (const scheme of ['dark', 'light'] as const) {
  test(`@visual admin-security-responses${scheme === 'light' ? '-light' : ''}`, async ({ page }) => {
    // @covers /console/security/signals/responses
    await serveSecuritySignalExamples(page);
    await page.route(
      (url) => url.pathname.endsWith('/api/v2/console/security_signal_responses'),
      (route) => route.fulfill({ json: SECURITY_RESPONSES_EXAMPLE }),
    );
    await page.goto(BASE_URL + '/console/security/signals/responses', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    if (scheme === 'light') await useLightScheme(page);
    await expect(page.getByTestId(`security-response-row-${SECURITY_RESPONSES_EXAMPLE.responses[0]!.id}`)).toBeVisible({ timeout: 20_000 });
    await noProgressBar(page);
    await settle(page);
    const name = `admin-security-responses${scheme === 'light' ? '-light' : ''}`;
    await expect(page).toHaveScreenshot(`${name}.png`, {
      fullPage: false,
      mask: [...adminVolatileRegions(page), page.getByTestId('security-response-time')],
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * Resolve in the signal drawer (ADR-0058 E7.3, issue 2431):
 * the console document is served with the re-identification action added
 * (no built-in role holds it), the actor is resolved with a reason, and the
 * answer is shown under Actor. The route answers the resolved example, so
 * the person is the same on every run.
 */
test('@visual admin-security-signal-reidentify', async ({ page }) => {
  // @covers /console/security/signals/$signalId
  await serveSecuritySignalList(page);
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/capabilities'),
    async (route) => {
      const response = await route.fetch();
      const document = (await response.json()) as { actions?: string[] };
      await route.fulfill({ response, json: { ...document, actions: [...(document.actions ?? []), 'security_signals_reidentify'] } });
    },
  );
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals/console/reidentify'),
    (route) =>
      route.fulfill({
        headers: { 'Cache-Control': 'no-store' },
        json: {
          signal_id: SECURITY_SIGNAL_DETAIL_EXAMPLE.signal_id,
          role: 'actor',
          outcome: 'resolved',
          person: { user_id: testGuid(42), display_name: 'Ada Lovelace', email: 'ada@example.com' },
        },
      }),
  );
  await page.goto(BASE_URL + '/console/security/signals/list', { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await page.getByTestId(`security-signal-row-${SECURITY_SIGNAL_LIST_EXAMPLE.signals[0]!.signal_id}`).click({ timeout: 20_000 });
  await page.getByTestId('security-signal-reidentify-actor').click({ timeout: 20_000 });
  const dialog = page.getByTestId('security-signal-reidentify-dialog');
  await openMuiSelect(dialog.getByRole('combobox'));
  await page.getByRole('option', { name: 'Incident investigation' }).click();
  await dialog.getByRole('button', { name: 'Resolve' }).click();
  await expect(dialog).toBeHidden({ timeout: 20_000 });
  await expect(page.getByTestId('security-signal-reidentify-answer')).toBeVisible({ timeout: 20_000 });
  // Closing the dialog returns focus to "Resolve the actor", and how far the
  // drawer scrolls for it depends on timing: the drawer body (the scroll
  // container) goes back to the top, and one frame passes, before the shot.
  await page.getByTestId('security-signal-drawer-body').evaluate((body) => {
    body.scrollTop = 0;
  });
  await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())));
  await expect
    .poll(() => page.getByTestId('security-signal-drawer-body').evaluate((body) => body.scrollTop))
    .toBe(0);
  await noProgressBar(page);
  await settle(page);
  await expect(page).toHaveScreenshot('admin-security-signal-reidentify.png', {
    fullPage: false,
    mask: adminVolatileRegions(page),
    stylePath: ADMIN_SCREENSHOT_STYLE,
    ...SNAPSHOT_TOLERANCE,
  });
});

/*
 * Security signals › Export (ADR-0058 E5.10, issue 2412), in both schemes:
 * an operator sink delivering and an administrator sink paused for a refused
 * credential with its dead letters and re-drive, served from the `v2.yaml`
 * sink examples (`../fixtures/securityExportExample`); the posture example
 * names no sink with signals off. The times are the examples' own.
 */
for (const scheme of ['dark', 'light'] as const) {
  test(`@visual admin-security-export${scheme === 'light' ? '-light' : ''}`, async ({ page }) => {
    // @covers /console/security/signals/export
    await serveSecuritySignalExamples(page);
    await page.route(
      (url) => url.pathname.endsWith('/api/v2/console/audit_export/sinks'),
      (route) => route.fulfill({ json: SECURITY_EXPORT_SINKS_EXAMPLE }),
    );
    await page.goto(BASE_URL + '/console/security/signals/export', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    if (scheme === 'light') await useLightScheme(page);
    await expect(page.getByTestId('security-export-sink-corp_siem')).toHaveAttribute('data-status', 'paused', {
      timeout: 20_000,
    });
    await expect(page.getByTestId('security-export-sink-webhook')).toBeVisible();
    await noProgressBar(page);
    await settle(page);
    const name = `admin-security-export${scheme === 'light' ? '-light' : ''}`;
    await expect(page).toHaveScreenshot(`${name}.png`, {
      fullPage: false,
      mask: adminVolatileRegions(page),
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * The administrator sink form (ADR-0058 E4.17, issue 2666): "Add sink" on
 * the Export tab over the same sink examples, with the settings route
 * answering a pseudonymous deployment default, so the form opens at
 * Pseudonymous beside two identified sinks and shows the mixed-mode
 * warning. Nothing is typed: no secret is ever on a baseline.
 */
test('@visual admin-security-export-sink-dialog', async ({ page }) => {
  // @covers /console/security/signals/export
  await serveSecuritySignalExamples(page);
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/audit_export/sinks'),
    (route) => route.fulfill({ json: SECURITY_EXPORT_SINKS_EXAMPLE }),
  );
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/audit_export/settings'),
    (route) =>
      route.fulfill({
        json: {
          administrator_sinks_enabled: true,
          deployment_identity_mode: 'pseudonymous',
          allowed_target_hosts: ['siem.acme.example'],
          backfill_max_age_seconds: 2592000,
        },
      }),
  );
  await page.goto(BASE_URL + '/console/security/signals/export', { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await page.getByTestId('security-export-add').click({ timeout: 20_000 });
  await expect(page.getByTestId('sink-identity-mixed')).toBeVisible({ timeout: 20_000 });
  await noProgressBar(page);
  await settle(page);
  await expect(page).toHaveScreenshot('admin-security-export-sink-dialog.png', {
    fullPage: false,
    mask: adminVolatileRegions(page),
    stylePath: ADMIN_SCREENSHOT_STYLE,
    ...SNAPSHOT_TOLERANCE,
  });
});

/*
 * Home of the emergency persona (ADR-0059 R3.3b, issue 2612): `emergency_access`
 * opens Break-glass alone, so Home is the request form with the sealed
 * sign-in runbook. The persona's own request follows the break-glass journeys,
 * so the page is served "no request" for the shot.
 */
for (const scheme of ['dark', 'light'] as const) {
  test.describe(`emergency persona (${scheme})`, () => {
    test.use({ storageState: STORAGE_STATE.personas.emergency_access });

    test(`@visual admin-home-emergency${scheme === 'light' ? '-light' : ''}`, async ({ page }) => {
      await page.route(
        (url) => url.pathname.endsWith('/api/v2/console/access/elevations/mine'),
        (route) =>
          route.fulfill({
            json: { request: null, approving_roles: ['admin', 'super_admin'], default_duration_minutes: 60, max_duration_minutes: 240 },
          }),
      );
      await page.goto(BASE_URL + '/console/', { waitUntil: 'domcontentloaded' });
      // The persona's console has one item: its expanded rail shows "Break-glass", not "Home".
      await adminShellSettled(page, 'Break-glass');
      if (scheme === 'light') await useLightScheme(page, 'Break-glass');
      await expect(page.getByTestId('admin-home-emergency')).toBeVisible({ timeout: 20_000 });
      await expect(page.getByTestId('break-glass-request-form')).toBeVisible({ timeout: 20_000 });
      await noProgressBar(page);
      await shootAdmin(page, `admin-home-emergency${scheme === 'light' ? '-light' : ''}`);
    });
  });
}

/*
 * Home and navigation of each built-in role (ADR-0059 R3.13b, issue 2618),
 * each as the persona that holds that role alone (`fixtures/adminPersonas`).
 * The emergency persona's Home is the request form, above. The landmark is
 * the persona's first area card; the queue counts follow what other specs
 * leave behind, so they are hidden (`admin-screenshot.css`), and the shot
 * waits until none still reads "Counting…", whose width differs from a count.
 */
const PERSONA_HOMES = [
  { role: 'super_admin', shot: 'admin-home-global-admin', firstView: 'people_projects', navLabel: 'Users' },
  { role: 'admin', shot: 'admin-home-platform-admin', firstView: 'people_projects', navLabel: 'Users' },
  { role: 'llm_manager', shot: 'admin-home-llm-manager', firstView: 'people_projects', navLabel: 'Tool prices' },
  { role: 'project_administrator', shot: 'admin-home-project-administrator', firstView: 'people_projects', navLabel: 'App and project requests' },
  { role: 'security_auditor', shot: 'admin-home-security-auditor', firstView: 'people_projects', navLabel: 'Home' },
] as const;

for (const persona of PERSONA_HOMES) {
  test.describe(`${persona.role} persona`, () => {
    test.use({ storageState: STORAGE_STATE.personas[persona.role] });

    test(`@visual ${persona.shot}`, async ({ page }) => {
      // @covers /console/
      await page.goto(BASE_URL + '/console/', { waitUntil: 'domcontentloaded' });
      await adminShellSettled(page, persona.navLabel);
      await expect(page.getByTestId('admin-home')).toBeVisible({ timeout: 20_000 });
      await expect(page.getByTestId(`admin-home-view-${persona.firstView}`)).toBeVisible({ timeout: 20_000 });
      await expect(page.locator('[data-testid^="admin-home-queue-count-"]', { hasText: 'Counting' })).toHaveCount(0, {
        timeout: 20_000,
      });
      await noProgressBar(page);
      await shootAdmin(page, persona.shot);
    });
  });
}

/*
 * A narrow window (issue 4789): `DataTable` drops a column below its
 * `hideBelow` width instead of scrolling the page sideways, so one list page
 * at a phone-like width shows the same table with fewer columns.
 */
test.describe('narrow window', () => {
  test.use({ viewport: { width: 640, height: 800 } });

  test('@visual admin-ai-instructions-narrow', async ({ page }) => {
    await page.goto(BASE_URL + '/console/ai-instructions', { waitUntil: 'domcontentloaded' });
    await adminShellSettled(page);
    await expect(page.getByTestId('platform-texts-edit-code_assistant')).toBeVisible({ timeout: 20_000 });
    await shootAdmin(page, 'admin-ai-instructions-narrow');
  });

  test('@visual admin-users-narrow', async ({ page }) => {
    await openUsers(page);
    await expect(page.getByTestId('admin-users-table')).toBeVisible();
    await shootAdmin(page, 'admin-users-narrow');
  });
});

test.describe('short window', () => {
  test.use({ viewport: { width: 1024, height: 600 } });

  test('@visual admin-nav-short-viewport', async ({ page }) => {
    await openUsers(page);
    const region = page.getByTestId('admin-nav-scroll');
    // The links overflow at this height, and the region (not the page) scrolls.
    await expect
      .poll(() => region.evaluate((el) => el.scrollHeight > el.clientHeight), { timeout: 10_000 })
      .toBe(true);
    await region.evaluate((el) => {
      el.scrollTop = el.scrollHeight;
    });
    await expect(page.getByTestId('admin-nav-user-button')).toBeInViewport();
    // The pinned link stays in view and outside the scrolling region.
    const killSwitch = page.getByTestId('admin-nav-open-kill-switch');
    await expect(killSwitch).toBeInViewport();
    await expect(region.getByTestId('admin-nav-open-kill-switch')).toHaveCount(0);
    await shootAdmin(page, 'admin-nav-short-viewport');
  });
});

/*
 * ── CLASSIFICATION: why a refusal screen gets a baseline and a stub does not ──
 *
 * `check-visual-coverage.mjs` enforces only `wiringStatus: wired`, on the
 * reasoning that a baseline of scaffolding makes the stub the official
 * reference and goes green forever. Two of the pages above look, from a
 * distance, like exactly that case, and they are not:
 *
 *  - **Service Descriptors** renders nothing but an `Alert`. But the page is
 *    FINISHED: the subsystem it would administer does not exist on this
 *    platform (the legacy provider hub; #201/ADR-0012 replace it with a
 *    different shape), the server answers 501, and the page renders THE
 *    SERVER'S OWN SENTENCE rather than a copy it carries. Pinning it is
 *    valuable precisely because it is the regression this port was built to
 *    prevent: if someone wires that endpoint to a stub returning 200 with an
 *    empty array, this baseline changes. A hardcoded explanation would not have.
 *  - **Configuration** renders its full section list with every section
 *    `Not available here`. Same argument: the section titles and every reason
 *    string come from the server's schema, so the screen is a photograph of
 *    what this deployment actually declares, and it moves the moment a section
 *    becomes available.
 *
 * The distinction from scaffolding is that scaffolding is UNFINISHED UI —
 * `RouteShell`, a heading with nothing under it — where the eventual screen is
 * meant to look different and a baseline would freeze the wrong thing. A
 * refusal is the finished screen. It is also distinct from `/help-center`,
 * which is EXEMPT in the coverage script: there the CONTENT is missing (every
 * card renders "No links configured" because nothing has been configured), not
 * refused, so the baseline would pin an unconfigured tenant rather than a
 * decision.
 *
 * ── NOT COVERED, and why ────────────────────────────────────────────────────
 *
 *  - `/console/audit` (Audit Trail). EXEMPT in
 *    `scripts/check-visual-coverage.mjs`, which prints the reason on every run.
 *    Short version: every visible thing on the screen is a function of the wall
 *    clock at seed time — the `Time` column is second-resolution local time,
 *    the two `DateRangeField`s render today's date, and the heatmap's column
 *    geometry and per-cell alpha are computed from where the rows fall inside
 *    the range. A baseline taken against one stack cannot match a stack seeded
 *    at a different time of day, which is every other stack. Masking is not a
 *    way out: what would have to be masked is the whole content area.
 *    WHICH day it is is no longer on that list: #214 pinned one timezone for
 *    the browser and the seed, and journey 29 freezes its clock to the day the
 *    fixture was written on. The MINUTE the seed ran is what still moves.
 *
 *  - The admin INDEX route (`/console/`). It renders `AdminUsers` — the same
 *    component, deliberately, rather than redirecting (`router.tsx` explains
 *    why) — so a baseline for it would be a second copy of `admin-users` under
 *    a different name. Journey 37 already asserts that the index marks the
 *    Users nav item active, which is the only thing that distinguishes them.
 *
 *  - The collapsed rail. `chat-empty-rail-collapsed` covers the equivalent
 *    state for the main app's sidebar; journey J37e asserts the admin rail
 *    collapses, survives a reload, and keeps its links reachable. A snapshot
 *    would add a PNG without adding a claim either of those does not make.
 *
 *  - Every dialog and drawer (`admin-secret-dialog`, `ProjectMemberDialog`,
 *    `ProjectActivityDrawer`, `ScheduleHistoryDrawer`) and the non-default tabs
 *    (`System Users`, `Internal` secrets, the three non-`Pending` App
 *    Requests tabs, the three non-default Roles scopes).
 *    Reachable and worth covering eventually; each is another PNG against the
 *    12MB budget and none is covered by a claim made here.
 */

/*
 * The console assistant's panel (ADR-0064 section 4, issue 3831), open over the
 * Users page beside a plan card: the panel and the turn are the browser's own, so
 * the picture holds no model text and no clock but the plan's fixed expiry.
 */
for (const scheme of ['dark', 'light'] as const) {
  test(`@visual admin-assistant-panel${scheme === 'light' ? '-light' : ''}`, async ({ page }) => {
    // @covers /console/users
    await stubAssistantPanel(page);
    await stubAssistantTurn(page, {
      id: AGENT_PLAN_EXAMPLE.id,
      summary: 'Set a monthly budget of 500 for Team Blue',
      steps: [{ summary: 'Set the monthly budget' }, { summary: 'Add an alert at 80 percent', danger: 'Sends an e-mail to the project owner' }],
      expiresAt: '2030-01-01T12:00:00Z',
    });
    await openUsers(page);
    if (scheme === 'light') await useLightScheme(page);
    await page.getByTestId('assistant-open').click();
    await page.getByTestId('assistant-input').fill('Set a budget for Team Blue');
    await page.getByTestId('assistant-send').click();
    await expect(page.getByTestId('assistant-plan-card')).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('assistant-working')).toHaveCount(0);
    await noProgressBar(page);
    await settle(page);
    // The panel alone: the Users page behind it has pictures of its own.
    await expect(page.getByTestId('assistant-panel')).toHaveScreenshot(`admin-assistant-panel${scheme === 'light' ? '-light' : ''}.png`, {
      stylePath: ADMIN_SCREENSHOT_STYLE,
      ...SNAPSHOT_TOLERANCE,
    });
  });
}

/*
 * AI instructions as a person who may read but not change it: the capability
 * document is served with the item at `read`, so the page shows the View only
 * notice and every control disabled.
 */
test('@visual admin-ai-instructions-read-only', async ({ page }) => {
  // @covers /console/ai-instructions
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/capabilities'),
    async (route) => {
      const response = await route.fetch();
      const document = (await response.json()) as { areas?: { items: { id: string; level: string }[] }[] };
      for (const area of document.areas ?? []) for (const item of area.items) if (item.id === 'ai-instructions') item.level = 'read';
      await route.fulfill({ response, json: document });
    },
  );
  await page.goto(BASE_URL + '/console/ai-instructions', { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await expect(page.getByTestId('admin-view-only')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('platform-texts-edit-code_assistant')).toBeVisible({ timeout: 20_000 });
  await shootAdmin(page, 'admin-ai-instructions-read-only');
});

/* The editor of one instruction: the text, the placeholders to keep and Reset to default. */
test('@visual admin-ai-instructions-edit', async ({ page }) => {
  // @covers /console/ai-instructions
  await page.goto(BASE_URL + '/console/ai-instructions', { waitUntil: 'domcontentloaded' });
  await adminShellSettled(page);
  await page.getByTestId('platform-texts-edit-edit_application_draft').click({ timeout: 20_000 });
  await expect(page.getByTestId('platform-texts-instruction-dialog')).toBeVisible({ timeout: 20_000 });
  await shootAdmin(page, 'admin-ai-instructions-edit');
});
