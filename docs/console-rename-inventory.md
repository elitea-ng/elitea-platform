# Elitea Admin becomes Elitea Console: the inventory

Story 1 of epic #4671 (issue #4780). It changes no code of the product.
Measured on `origin/main` at `a0d14cdade` on 2026-12-27, by reading the code
and the files, with `git grep` and the two scripts in
`scripts/console-rename/`. Nothing was built or run against a stack. Where a
claim could not be verified it is marked **(not verified)**.

Stories are named by their number in the epic: story 2 is #4781 (server),
3 is #4782 (API and MCP), 4 is #4783 (web), 5 is #4784 (links), 6 is #4785
(docs), 7 is #4786 (tests and gates), 8 is #4787 (names inside the code).

Decisions of the owner (2026-12-24) that frame this list: the menu entry is
"Console"; the API is renamed as well; there are no redirects and no aliases.

## 0. How to make the numbers again

```
node scripts/console-rename/survey.mjs --ref origin/main              # counts per place
node scripts/console-rename/survey.mjs --ref origin/main --list "<label>"   # the files of one row
node scripts/console-rename/api-paths.mjs --root <repo root> --verify-extras > docs/console-rename-api-paths.md
```

`api-paths.mjs` reads `v2.yaml` and `administration_surface.txt`, writes the
table of section 3 into `docs/console-rename-api-paths.md`, and exits with 1
when two old paths meet on one new path, when a new path exists already, when
a segment holds the word and is neither renamed nor listed as kept, or (with
`--verify-extras`) when one of the three routes that no file lists has moved.
It was checked against three planted cases (a new path that exists, two old
paths on one new path, an unhandled segment); each one fails.

## 1. The main findings

1. **The spec does not hold every route.** 152 of 598 spec paths have an
   `admin` segment, as the epic says. The driven router registers at least 58
   more routes under `/admin` that `v2.yaml` does not list (gateway, identity
   providers, SCIM, e-mail, toolkit types, the `{mode}` routes), and one more
   outside it: `GET /elitea_core/admin/administration`. The table has 269
   rows (242 from the spec and the surface file, 27 more from the router walk of
   `TestWriteConsoleRoutesForTheRenameTable`: the gateway routes and others that
   were on no list). A gate that only reads the spec would pass while routes keep the
   word. Gate 1 of story 7 must walk the router (`chi.Walk`).
2. **A mode value is not a path segment.** In 21 routes the word is the value
   of a `{mode}` or `{scope}` parameter (for example
   `POST /projects/project/{mode}`, `GET /admin/system_info/{mode}`). The
   path text does not change; the accepted value does. The sealed-session
   surface, the elevation rules and the reason rules decide by comparing the
   parameter with the stored mode `administration`
   (`adminaccess/administration_surface.go:60,80`). If the URL value becomes
   `console` and these comparisons are not changed in the same step, those
   routes leave the surface and refuse the sealed session, or the old value
   still answers. This is the largest piece of real code in story 3.
3. **Old value and new path can meet by accident.** 8 pairs of routes arise: a route becomes
   `/console/<x>/console/...` (or `<resource>/console`) beside a `{mode}` twin of
   the same shape (list at the end of the table). After the change the twin would answer the old value
   `administration` unless it refuses it. That would be an alias nobody
   wrote. Each needs a test that the old value is refused.
4. **Lists of prefixes decide silently.** `middleware/audit.go:131`
   (`/api/v2/admin/`: which requests write an audit row),
   `middleware/maintenance.go:141` (`/api/v2/admin`: which requests
   maintenance never refuses), `adminsurface/surface.go:18,35` and
   `adminaccess/action_rows.go:7`. A prefix that is not renamed does not fail:
   audit rows stop and the console is refused during maintenance. Story 3
   needs a test that walks the router and checks that every route of the
   console group is covered by each list.
5. **The MCP audience is stored and revoked by path.**
   `nativeauth/resource.go` (`audienceOfKind` and `RevokeAudience`) compare
   the stored `resource` of a session with `AdminMCPPath`. After the rename a
   session for `/mcp/admin` is refused (the table does not name it) but is no
   longer found by the revoke that runs when agentic administration is
   switched off. It lives until its lifetime ends (8 hours). Story 3 should
   revoke the old audience once, in the same release (see 4.6).
6. **Stored audit rows hold the old route and the code reads it.** The role
   suggestion (`api/v2/adminaccess/suggestion.go`, last 90 days) looks up the
   stored `http_route` in the action table, which is keyed by route. After
   the rename the old rows resolve to nothing. See 4.7.
7. **Some routes in the console namespace are called by every user of the
   app**, not by console users: `/admin/system_info/prompt_lib` and
   `/admin/plugin_config_values/prompt_lib/resources` (help centre),
   `/admin/users/default/{id}` (the project settings Members page, per the
   comment at `router.go` near line 4515; `roles/default/{id}`: caller **not verified**), `GET /auth/permissions/administration` (the account menu decides
   from it whether to show the Console entry). They move with the rename;
   a bundle of the app and the server must change in one release.
8. **Released what's-new entries link into the section that moves.** 180
   entries link to `/admin/...` pages of the docs, and 93 pages outside the
   section do too. Story 6 says earlier entries stay as they are and that no
   page may link the old address; both cannot hold (see section 7).
9. **The fixed title.** `src/entries/admin/index.html` has the fixed
   `<title>Elitea AI Admin</title>`. The nav title already uses the product
   name (`pages.admin.nav.title` is `{{product}} Admin`), so a client-branded
   build still shows "Elitea AI Admin" in the tab until the page sets it.
10. **Nothing to change at the sign-in providers.** The registered redirect
    addresses are `/auth/oidc/callback` and `/auth/saml/acs`; no path of the
    sign-in flow contains `/admin`. All cookies have `Path=/`. The Helm
    ingress path is `/`. The content security policy names no path.
    (All verified, section 4.)
11. **A tracked build file names the address.**
    `apps/elitea-web/tsconfig.tsbuildinfo` is committed and holds the old
    path; it must be regenerated, not edited.

## 2. The inventory, by story

Counts come from `survey.mjs`. "Mechanical" means one search and one
replacement that the rename script can repeat; "thought" means a person
decides and the line is listed.

### Story 2 (#4781): the server serves `/console/`

Mechanical groups

| Group | Count and search | Old to new |
| --- | --- | --- |
| Go files that name `/admin/app` | 29 files in `services/elitea-main` (`git grep -l '/admin/app' -- services/elitea-main`) | `/admin/app` to `/console` |
| Test files of the server naming the address | included in the 29 | same |

Thought, one by one

| File and line | What it holds | New value |
| --- | --- | --- |
| `cmd/elitea-main/main.go:3624` | `BasePath: "/admin/app"` of the console handler; `router.go:2452` mounts it | `/console` (the mount follows, no other literal) |
| `internal/api/adminui/handler.go` (doc lines 32, 122, 195) and `adminui/*_test.go` | the base path in comments and tests; `ViteBaseURI`; asset path rewrite `./assets` to `BasePath/assets`; `/brand/*` | follows the constant |
| `internal/api/browserauth/sealed.go:79` | `SealedLandingPath = "/admin/app/"`, where a sealed sign-in ends | `/console/` |
| `internal/api/v2/adminplans/handler.go:38` | `ConsolePath(planID)` = `/admin/app/plans/<id>`; used by `approval.go:148` (the stored return of a step-up), `slots.go:28`, `api/admin_mcp.go:148-149` | `/console/plans/<id>` |
| `internal/agenticadmin/plans/service.go:80` | default `ConsoleURL` of a plan (the router overrides it) | same |
| `internal/adminaccess/notices.go:87` | `ElevationApprovalPath`: `/admin/app/break-glass/requests/<id>`, built when the notice is sent (`notices.go:501`) | `/console/break-glass/requests/<id>` |
| `internal/application/mailer/access_notice.go:23` | `consoleHomePath = "/admin/app/"` | `/console/` |
| `internal/application/mailer/security_signal.go:31` | `securitySignalsConsolePath`; also used by `security_signal_digest.go:112` and `security_signal_route.go:146` | `/console/security/signals` |
| `internal/freshauth/freshauthtest/suite.go:38` | a fixture return path `/admin/plan?id=1` | any same-origin path; rename for the gate |
| `services/elitea-main/Containerfile:5,43,47` | comments naming `/admin/app`, `dist/admin`, base `'/admin/app/'` | text; the stage `admin-builder` and `ADMIN_UI_STATIC_DIR` are story 8 |
| `deploy/scripts/standalone-stack.sh:1100` | prints `admin console http://HOST:PORT/admin/app/` | `console http://HOST:PORT/console/` |
| `deploy/README.md:513,547` and `docs`-like text in `deploy/helm/elitea/*.md`, `values*.yaml` comments (`values.yaml:3897,6796`, `values-auth-minimal.yaml:174`, `NATS.md:305`) | prose naming `/admin/app/...`, `/api/v2/admin/...`, "Admin > ..." | text |
| `README.md:39` | table row "the admin console at `/admin/app/`" | `/console/` |

Checked and not changed

- Cookies: every cookie of the sign-in code is set with `Path=/` (browserauth,
  v2/auth, nativeauth, browsersession, sealed). The two that are not
  (`credentialconsent/entra.go` `/api/v2/credential_consent/`, the shared-chat
  unlock cookie) name no `/admin`. The story's "cookie paths follow the new
  address" has nothing to do; keep a test that says `Path=/`.
- Content security policy: `spaContentSecurityPolicy` names no path of the
  console; the report endpoint is `/api/v2/telemetry/csp`
  (`check-csp-report-endpoint.mjs` keeps the three in step). Nothing changes.
- Helm: `main.ingress.path` is `/` (`values.yaml` near line 3207) and the
  Gateway API route has the same shape. No chart template names `/admin`.
  `ADMIN_UI_STATIC_DIR` (`values.yaml:3778`, three compose files, two native
  scripts, `Containerfile:182`) names a directory, not an address (story 8).
- `internal/api/v2/conversations/changes.go:282` `base + "/admin"` is a cursor
  scope word (admin or member), not an address. Stays.
- The sign-in `target_to` check (`browserflow.CanonicalReturnTarget`,
  `freshauth.ValidReturnTo`) accepts any same-origin path; there is no
  `/admin` allow-list to change.

### Story 3 (#4782): API paths and the MCP address

Mechanical groups

| Group | Count and search | Rule |
| --- | --- | --- |
| API paths with an `admin` or mode segment | 269 rows, section 3 | table |
| Route lines in `router.go` with a static `administration` segment | 72 (`grep -c '"/[A-Za-z_{}/-]*administration' router.go`) | segment to `console` |
| Go test files naming `/api/v2/admin`, `/admin/` or `/mcp/admin` | 305 (`git grep -l -E '/api/v2/admin\|/admin/\|mcp/admin' -- 'services/elitea-main/**/*_test.go'`) | table |
| Web: importers of the generated client `generated/admin/admin` | 146 files | only if the tag is renamed (decision D5) |
| Web: generated `admin.ts` (426 path texts), `admin.msw.ts` (193), `endpoints.manifest.json` (19), `mutator.test.ts` (12) | generated | regenerate with the commands of the batch rules (`check-generated-client.mjs --write`, `build-route-wiring-map.mjs`, `check-spec-examples.mjs`, counts in `check-endpoint-manifest.test.mjs`) |
| `v2.yaml` text that is not a path key | 69 lines (descriptions, examples; for example lines 38507 and 38808 hold an example `route:` `/api/v2/admin/gateway/providers/administration/{providerID}`) | text |

Data files that hold routes (regenerate with their own update flag where one
exists; never by hand)

| File | Lines | How |
| --- | --- | --- |
| `internal/adminaccess/administration_surface.txt` | 283 | `UPDATE_GOLDEN=1` on `TestSealedSurfaceMatchesTheDrivenSurface` |
| `internal/adminaccess/testdata/actions.golden` | 236 | its update flag; `check-critical-actions-note.mjs` reads it |
| `internal/api/testdata/separation_matrix.txt`, `separation_matrix_writes.txt` | 365, 42 | `go test ./internal/api/ -run TestSeparationMatrixMatchesTheRouter -update` (named in its header) |
| `internal/api/v2/adminmcp/admin_mcp_not_exposed.txt` | 213 | kept by hand: the routes that the MCP tools do not expose; text rule |
| `internal/api/testdata/admin_identity_legacy.golden`, `central_project_admin_legacy.golden`, `role_name_literals.reviewed` | 42, 8, 11 | their update flags |
| `internal/api/v2/adminmcp/testdata/tools/*.golden.json` | 12 files, one line each | `go test ./internal/api/v2/adminmcp -run Golden` with update |
| `api/openapi/client-contract/v2.lock.json` | 1 operation | `-update` of `TestClientContract`, v2 only |
| `api/openapi/client-contract/v1.lock.json` | 1 operation | never edited |
| `libs/jsonschema/audit/v2/testdata/admin_audit_*.golden.json` | 6 files | samples of the export: new routes in the samples |

Thought, one by one

| Place | What it holds | New value or action |
| --- | --- | --- |
| `router.go:3489` | `r.Route("/admin", ...)`: the whole group | `/console` |
| `router.go:6979, 6992` | `/admin/administration` and `/admin_published_agents/administration` under `/elitea_core` | see section 3 |
| `adminaccess/administration_surface.go:60,80` | `param("mode") != ModeAdministration` | map the URL value `console` to the stored mode in one helper; refuse `administration` (finding 2) |
| `adminsurface/surface.go:18,22,35,38` | prefix `/api/v2/admin`; `segment == "administration"` | `/api/v2/console`; the literal segment becomes `console` |
| `adminsurface/composed.go` | 28 route constants and `strings.ReplaceAll(..., "{mode}", auth.PermissionModeAdministration)` at line 550 | constants follow; line 550 builds a request path and must use the URL value `console` |
| `adminaccess/action_rows.go:7` | `adminPrefix = "/api/v2/admin"` | `/api/v2/console` |
| `adminaccess/reason.go:75-81`, `critical_change.go` (15 keys) | keys of the form `METHOD /api/v2/admin/... name` | keys follow the route; the action name stays |
| `middleware/audit.go:131`, `middleware/maintenance.go:141` | prefix lists (finding 4) | follow; add the router-walk test |
| `v2/workeregress/handler.go:27` | `HostsPath = "/admin/worker_egress/hosts"` (a path without `/api/v2`, used by a caller outside the router) | `/console/worker_egress/hosts`; who calls it is **(not verified)** |
| `adminmcp/tools_*.go`, `resources.go:54`, `tools_hand.go:46,142` | about 20 route constants of the MCP tools, `ConsoleRoute = "/api/v2/admin/console"` | follow the table |
| `adminmcp/tools_sso_setup.go:172` | the MCP tool schema enum `["project","administration"]` for a stored mode | **stays** (a stored value) |
| `adminmcp/tools_onboard_team.go:604` | `Path: {"mode": "administration"}` for a route with a `{mode}` | the URL value: `console` |
| `modes.go:162,353`, `cmd/.../credential_governance_migrate.go:929`, `identityrepo/global_administrator.go:79` | texts that tell a person which route to call | the new routes |
| `nativeauth/resource.go:42` | `AdminMCPPath = "/mcp/admin"`; used by `admin_mcp.go:60,88,211`, `native_auth_config.go:61,78`, `adminmcp/metadata.go:17,24`, `admission.go:18`, `consent.go:66`, `plans/approval.go:186`, `apply.go:90`, `tools_*.go` | one constant: `/mcp/console` |
| `nativeauth/resource.go` `audienceOfKind` SQL | builds the stored-resource match from the constant | follows; plus the one-time revoke (4.6) |
| `native_auth_config.go:61,78` | `RevokeAudience(AdminMCPPath)` | follows; see finding 5 |
| `adminmcp/metadata.go:17` | `ProtectedResourceMetadataPath` = `/.well-known/oauth-protected-resource` + `/mcp/admin` | `.../mcp/console` |
| `apps/elitea-mobile/src/api/queries/devices.ts:37` | label for `path === '/mcp/admin'` ("Administration") | add `/mcp/console`; the old path then reads "Other endpoint" |
| `conformance/adminmcp/mcpclient/discovery.go:19` and 9 more files | `ResourcePath = "/mcp/admin"`; tests | `/mcp/console`, plus a case that a token for the old address is refused |
| `apps/elitea-mobile/src/api/queries/securitySignal.ts:131`, `securitySignalScreen.test.tsx:31`, `generated/elitea.gen.ts:45`, `contract/README.md` (4 rows) | `/admin/security_signals/{signal_id}`, the only client operation under `/admin` | the neutral path (D4), added in an EARLIER release |
| `docs/client-feature-parity.md` | one line naming the address | text |

### Story 4 (#4783): web

Mechanical groups

| Group | Count and search | Rule |
| --- | --- | --- |
| Web files naming `/admin/app` | 114 (`git grep -l '/admin/app' -- apps/elitea-web`): 57 in source and scripts, 56 in `e2e`, plus `parity/screenshot-index.json` (90 lines) and `tsconfig.tsbuildinfo` | `/admin/app` to `/console` |
| Web files naming an API path `/admin/...` in source | 121 (`survey.mjs` row "API paths") | table |

Thought, one by one (base path literals: there are seven separate ones today)

| File | Holds | New value |
| --- | --- | --- |
| `vite.config.ts:387,465-473` | `base: '/admin/app/'` of the admin mode; comments on the Go handler | `/console/` |
| `src/pages/admin/router.tsx:12,53` | `ADMIN_BASE_PATH = '/admin/app'` | one shared constant (see order of work, step A) |
| `src/widgets/account-menu/lib/adminPortal.ts:13` | `ADMIN_PORTAL_PATH = '/admin/app/'`; `adminPortalUrl(origin)` also used by the desktop app | `/console/` |
| `src/shared/config/securitySignalsConsole.ts:25` | `base: '/admin/app'` for the bell row | same constant |
| `src/pages/admin/ConfigurationDelegationStatus.tsx:35` | an absolute `href="/admin/app/delegation-review"` | same constant |
| `src/pages/admin/accessTabs.ts:82`, `auditVia.ts:21` | `/admin/app/access?tab=`, `/admin/app/plans/<id>` | same constant |
| `src/pages/admin/AdminNavFooter.tsx:34` | `USER_APP_PATH = '/app/'` | **stays** (the app) |
| `src/entries/admin/index.html:6` | `<title>Elitea AI Admin</title>` (a fixed name) | the page sets `document.title` from the product name: "<Product> Console" |
| `src/entries/admin/index.html:31`, `main.tsx`, `adminUiConfig.ts`, 3 test harnesses, `e2e/journeys/admin/admin.users.spec.ts` | the marker `<!-- admin_ui_config -->` and `window.admin_ui_config` | story 8, together with `adminui/handler.go:285-287` (both sides move in one change) |
| `src/pages/admin/adminUiConfig.ts:67` | fallback user label `'Admin'` (also the server comment at `adminui/handler.go:66,180`) | "Console" or the person's address; thought |
| `src/shared/i18n/en.json` `widgets.accountMenu.adminPortal` | "Admin portal" | "Console" (decision 1) |
| `pages.admin.nav.title` | `{{product}} Admin` | `{{product}} Console` |
| `pages.admin.nav.ariaLabel` | "Admin navigation" | "Console navigation" |
| `pages.helpCenter.empty.generic`, `.interactiveTours`, `.videoLibrary` | "... in Admin > Configuration > Help Center." | "Console > ..." |
| `pages.settings.security.description` and `ProjectSecurity.tsx:49` | prose that names the console place | **(not verified: read the sentence)** |
| `pages.admin.audit.type.adminTask`, `pages.admin.roles.tab.admin`, `pages.admin.retention.class.adminAudit`, `pages.admin.microsoftApps.checklist.consentLabel` | "Admin Task", "Admin Roles", "Admin audit trail", "Admin consent URL" | **stay**: they name a role, a record or a Microsoft term, not the place |
| `pages/agents/useApplicationTabs.tsx:38`, `pages/pipelines/usePipelineTabs.tsx:38` | tab label `'Admin'` of an agent or pipeline | **stays** unless the owner says otherwise: it is a tab of the agent, not the console **(not verified: what the tab holds)** |

The i18n search: `node -e` over `en.json` for values with the word found 82
values with `admin` or `administration`; only the rows above name the place.
The 18 language files plus English need the changed keys (the `i18n` check
enforces it).

Browser storage (origin-scoped, not path-scoped, so a new base path does not
hide them): `localStorage` `admin.nav.collapsed`, `admin.nav.view`,
`admin.nav.view-pages`; `sessionStorage` `admin-critical-action` (a refused
critical write kept across a sign-in for 10 minutes). Section 4.

### Story 5 (#4784): links from outside the console

| Place | What it holds | Built or stored |
| --- | --- | --- |
| `web: widgets/account-menu/lib/adminPortal.ts`, `ui/AccountMenu.tsx:272` | the entry; the desktop app opens `adminPortalUrl(host.origin)` in the browser | built when shown |
| `web: features/notifications/lib/securitySignal.ts` | bell row: base from `securitySignalsConsole.ts` plus the stored relative link | built when shown |
| `server: securitysignal/notify/bell.go:75` | stores `/security/signals/<id>?scope=central` (relative, no base) | stored, no base in it |
| mailer constants (story 2 table) | the address of a mail | built when the mail is rendered |
| `adminaccess/notices.go:501` | approval page of a break-glass request | built when the notice is sent |
| `adminmcp/apply.go:262,317`, `tools_plan_verbs.go:76,260,286` | `console_url` in tool answers | built when answered |
| `mobile: api/queries/devices.ts:37` | the label of the connected-client row by endpoint path | built when shown |
| `docs/client-feature-parity.md` | one line | text |
| `apps/elitea-mobile/contract/README.md` | rows naming `/admin/...` and `/mcp/admin` | text; history of the contract: keep the rows that describe earlier releases |
| CLI (`apps/elitea-cli`), `extensions/`, `blueprints/`, `brand/`, `libs/ts`, desktop `src-tauri` | no hit for `/admin`, `/mcp/admin` or "admin console"; one test fixture URL `https://127.0.0.1:8080/admin` in `browser_pane.rs:2001` (a generic refusal test) | nothing to change (verified by `git grep`; the "Pi extension" was not found in the tree: **not verified** where it lives) |
| Rust services and libraries | only third-party endpoints (`jira`, `keycloak`, `sonar` toolkits) and notes under `services/elitea-worker-rust/docs/source-mapping` | nothing to change |
| `services/elitea-llm-gateway` | comments naming `PUT /admin/gateway/budget-alerts` (5 files) | comment text |

### Story 6 (#4785): docs

| Place | Count and search | Rule |
| --- | --- | --- |
| The section | 43 pages under `apps/elitea-docs/src/content/docs/admin/` (`git ls-tree -r origin/main apps/elitea-docs/src/content/docs/admin`) | move to `console/` |
| Links inside the section to the section | 387 links of the form `](/admin/...)` | rewrite |
| Pages outside the section that link into it | 93 pages | rewrite |
| What's new entries that link into it | 180 entries (and 4 name `/admin/app` or an API path as text) | see section 7 |
| Other pages that name `/admin/app`, `/api/v2/admin` or `/mcp/admin` | 15 pages (`survey.mjs` row) | text |
| `docs/` outside upgrading | 4 files (`survey.mjs --list` names them) | text |
| Released upgrade notes under `docs/upgrading/` | 91 files name an old address as text; 0 link into the docs section | **stay** (they describe what was true) |
| `apps/elitea-docs/astro.config.ts:35` | icon map keyed by the group label `Admin` | `Console` |
| `apps/elitea-docs/shots.manifest.ts`, `src/screenshots` | 17 screenshot files with `admin` in the name | new screenshots; file names follow |
| `scripts/ci/tier-paths.json:220-221` | two doc paths `docs/admin/...` | follow the move |
| `apps/elitea-docs/scripts/admin-roles-upgrade.*`, `deployment/upgrade-administrative-roles.mdx` | the page about administrative roles | **stay** (names the roles) |

### Story 7 (#4786): tests and gates

| Place | Count | Rule |
| --- | --- | --- |
| `apps/elitea-web/e2e` files naming `/admin/app` | 56 | address |
| `e2e/journeys/admin/` directory | 49 files | the directory name is story 8; the lane filter paths follow |
| `scripts/ci/e2e-lane-filter.sh:138-144`, `e2e-lane-filter-test.sh:188-201` | file path patterns `journeys/admin/...`, `conformance/adminmcp/` | follow a directory move only |
| `scripts/ci/tier-paths.json`, `check-retention-classes.mjs`, `landed-line-survival-allowlist.txt` | paths under `pages/admin/` | follow story 8 |
| `scripts/ci/check-critical-actions-note.test.mjs:13-15`, `check-csp-report-endpoint.mjs:64` | fixtures with `/api/v2/admin/...` rows; the path of `adminui/handler.go` | table; path follows story 8 |
| `apps/elitea-web/scripts/check-visual-coverage.mjs` (8 rows), `docs-shots-merge.mjs`, `e2e-journey-shape.test.mjs`, `e2e/visual/*` (2 files with `admin` in the name) | the routes under `/admin/app/...`; visual baselines | list the pictures; never record baselines |
| `.github/workflows/ci-web-e2e.yml:514-572` | the project `admin-mcp-reads`, `conformance/adminmcp` | names of projects: story 8; the address: story 3 |
| `deploy/helm/tests/render-capabilities.sh:281-284` | a check named after `ADMIN_UI_STATIC_DIR` | story 8 |

Gates (proposal): (1) a Go test that walks the router and fails for a route
with an `admin` segment or the mode word `administration` that is not on a
list; the same check for the spec, which `api-paths.mjs` can do with the
reverse rule. (2) A text gate for visible words with a list of allowed
places. The allow-list holds, each with a reason: permission, role and audit
names; stored modes; `admin_scopes`; the Microsoft "admin consent" term;
released upgrade notes and (by decision D7) the link targets only of released
what's-new entries.

### Story 8 (#4787): names inside the code

Counted: `src/pages/admin` 688 files, `src/entries/admin`, `e2e/journeys/admin`
(49 files), Go packages `internal/api/v2/admin`, `adminaccess`, `adminmcp`,
`adminplans`, `adminsurface`, `adminui` (297 files under `internal/api/v2`
alone), `ADMIN_UI_STATIC_DIR` (`Containerfile:182`, 3 compose files,
`deploy/native/*.mjs`, `values.yaml:3778`, `env-drift-allowlist.txt:69`),
`window.admin_ui_config`, the Containerfile stage `admin-builder`, the build
output `dist/admin`, `scripts/e2e/build-native-bin.sh`, the localStorage keys.
Two lines of `env-drift-allowlist.txt` (`ADMIN_UI_API_URL`,
`ADMIN_UI_BASE_PATH`) name variables that no code reads (verified by
`git grep`): they can go without anyone noticing.

An operator can have `ADMIN_UI_STATIC_DIR` in own values (the chart renders it
and `render-capabilities.sh` checks it), so the setting keeps its name or
reads both for one release; the story says so already.

## 3. The table of API paths

`docs/console-rename-api-paths.md` (generated by `api-paths.mjs` with the router walk, 269 rows).
Classes: `admin` (131 spec, 22 router), `admin+mode` (21 spec, 26 router),
`mode` (16 spec: only the mode literal), `param-value` (20 router, plus
`/admin/auth_users/{mode}` in the spec: the path text stays, the accepted
value changes), `kept` (2), `special` (1), `mcp` (2), `ui` (1).

Recommendations for the paths where the word is not a plain segment

| Path | Recommendation | Why |
| --- | --- | --- |
| `/elitea_core/admin_published_agents/administration` | `/elitea_core/published_agents/console` (an override in the script) | The prefix names the old place; the shape `<resource>/<mode>` matches its neighbours (`audit/administration`, `project_budgets/administration`). No `published_agents` path exists. |
| `/admin/{mode}`-like routes (`system_info/{mode}`, `projects/{mode}`, `maintenance/{mode}`, `plugin_config_schemas/{mode}`, `permissions/{scope}/{mode}`, `roles/{scope}/{mode}`, `auth_users/{mode}`, ...) | Keep the path text. The URL value becomes `console`; the handler maps it to the stored mode `administration` in one helper; the old value is refused with a test per route. | The path parameter is also the stored mode in many handlers. `scope` may carry `administration` as well: which handlers read the value is **not verified** and needs a pass over `adminHandler.*`. |
| `/projects/project/{mode}` (POST), `/projects/project/{mode}/{projectID}` (DELETE), `/configurations/configuration(s)/{mode}/...`, `/elitea_core/audit/{mode}` and four more audit reads | Same rule. They are not under `/admin` but the console calls them with the value `administration`. | |
| `/auth/permissions/administration` | `/auth/permissions/console` | The mode word, same rule as `audit/administration`. Called by the account menu of the app for every user, so the app and the server change together. The path beside it, `/auth/permissions/prompt_lib/{project_id}`, stays. |
| `/auth/token/admin_scopes`, `/auth/token/{token_id}/admin_scopes` | Keep | They name the database column `admin_scopes` (migration 0265) and the body field of the same name. The word is not an `admin` segment, so gate 1 passes. |
| `/admin/scim_group_bindings/administration/administration_roles` | `/console/scim_group_bindings/console/administration_roles` | `administration_roles` names the kind of role; kept (script KEEP list). |
| `/elitea_core/admin/administration` | `/elitea_core/console/console`, or remove the route | It is the service-descriptor listing (`ServiceDescriptors`). No call in web, mobile, CLI or the tree found. Whether anything outside calls it is **not verified**; an unused route should go. |
| `/admin/console`, `/admin/console/items/{item_id}` | `/console/capabilities`, `/console/capabilities/items/{item_id}` (override in the script; decided, D2) | The plain rule would give `/console/console`; the owner chose `capabilities`. The operation ids stay. |
| `/admin/system_info/prompt_lib`, `/admin/plugin_config_values/prompt_lib/resources`, `/admin/users/default/{id}`, `/admin/roles/default/{id}` | Mechanical: `/console/...` | Called by users of the app. A neutral home would be nicer but is a design change; do it later if wanted. |
| `/mcp/admin` | `/mcp/console` | Owner decision. Discovery document and audience follow (section 4.6). |
| `/admin/app/` | `/console/` | Owner decision. Not under `/api/v2`. |

The tag `admin` of 206 operations in `v2.yaml` drives the generated client
directory `generated/admin/` (146 importers). See decision D5.

What an old address answers: a path outside `/api/v2` (such as `/admin/app/`)
is a plain not-found. Under `/api/v2` the router authenticates first and then
looks up the route (`router_unknown_path_status_test.go`): an old API path
answers not-found for a caller with a credential and the sign-in refusal for
a caller without one, like any other unknown path. Story 3's acceptance
sentence should say "like any other unknown path", not "404".

## 4. Stored values that hold an address or a path

For each: stored or built when shown, and what an old one does after the
change. There are no redirects, so an old address ends in "not found".

| # | Value | Stored or built | After the change |
| --- | --- | --- | --- |
| 4.1 | Bell notification of a security signal | Stored: meta `link` is relative (`/security/signals/<id>?scope=central`, `bell.go:75`); the web adds the console base when the row is shown (`securitySignal.ts`) | Works: old rows get the new base. An old cached web bundle builds the old address until reloaded. |
| 4.2 | Break-glass access notices (`elitea_auth.admin_access_notices`) | The row holds kind and detail (the action name), no address. The approval address is built when the mail is sent (`notices.go:501`) | Notices not yet sent carry the new address. Mails already sent keep the old link and open not-found. The upgrade note says so. |
| 4.3 | Security signal mails and digests | The queued payload holds `console_link` (a boolean); the address comes from the mailer constants when rendered | Same as 4.2. |
| 4.4 | Plans of the administration tools | Built when read: `Service.finish` sets `ConsoleURL` and slot URLs from the config; no table column holds them (searched migrations and `plans/store.go`). A tool answer carries `console_url` of that moment. A plan lives 30 minutes. | The next read gives the new address. A transcript of an AI client that kept an old link opens not-found. |
| 4.5 | Return addresses | (a) Step-up: `freshauth` pending row `return_to` (`ReturnTo: ConsolePath(planID)`), lifetime `FlowLifetime` 10 minutes, pruned after 24 hours. (b) Sign-in: `target_to` in the signed state cookie of the attempt (OIDC `<nonce>\|<target>.<mac>`; SAML signed cookie; the form and chooser carry it in the page). (c) the sealed landing is a constant. (d) the web's own return (`App.tsx:263`, the current path). | A flow that started before the change and ends after it returns to the old address once and opens not-found; flows last minutes. No allow-list names `/admin`, so new returns work. |
| 4.6 | OAuth resource identifiers and tokens for `/mcp/admin` | Stored: the session and the authorization request hold the full audience `{origin}/mcp/admin` (`native_authorizations.resource`). The table of resources names the new path only (`Resources.ByPath`). | A token or a request for the old address is refused at every resource server. The revoke by audience no longer finds the old rows, so they would only expire (8 hours). **Recommendation:** one new numbered migration (renumbered at merge) that ends every authorization and session whose resource path is `/mcp/admin`, with the reason used for the switch-off. Every MCP client is set up again with `/mcp/console` and signs in again; the discovery document moves to `/.well-known/oauth-protected-resource/mcp/console`. The conformance client gets one case: a token for the old address is refused. |
| 4.7 | Audit rows (`centry.audit_events`) | Stored and immutable (hash chain): `action` is `METHOD /api/v2/admin/...` and `http_route` holds the route pattern. New rows carry the new route. | (a) Exports to receivers: the values of `action` and `http_route` change from the day of the change; event types and field names do not. A receiver rule that matches `/api/v2/admin` must change; the upgrade note says so. (b) The role suggestion reads the last 90 days of `http_route` and resolves each against the action table (`ResolveRecordedAction`): old rows resolve to nothing for 90 days. **Recommendation:** translate a recorded old route to the new one inside that resolver (it is a read of history; no request is answered), generated from the same table, removable after 90 days. Needs the owner's yes (D3). (c) The audit prefix list must cover the new prefix (finding 4). |
| 4.8 | Security signals (`signal.api`) | Stored: a route template, checked against the router's own table at start (`securitysignal/grammar.go` `RouteTable`) | Stored signals keep the old template. A client that still sends an old template has it dropped by the grammar. Which clients send `api` with a console route is **not verified**. |
| 4.9 | Registered redirect addresses at identity providers | The addresses are `{origin}/auth/oidc/callback` and `{origin}/auth/saml/acs` (`util.go:89`, `saml.go:94`); no `/admin` in them or in the fresh sign-in routes | An operator changes **nothing** at the identity provider. Operators of a proxy, WAF, access policy or monitor that names `/admin`, `/admin/app` or `/mcp/admin` change it (upgrade note). Native clients' registered redirect addresses are loopback or custom schemes and do not name the path. |
| 4.10 | CSP reports | Not stored with a path: the signal keeps the directive and the blocked host only (`cspreport.go`); the report endpoint is `/api/v2/telemetry/csp` | Nothing to do. |
| 4.11 | Browser storage keys | `localStorage` `admin.nav.collapsed`, `admin.nav.view`, `admin.nav.view-pages`; `sessionStorage` `admin-critical-action` (holds a refused critical write for up to 10 minutes) | Keys are per origin, so they survive a new base path. Keep the names (story 8 may rename them: a renamed key only resets a preference). A draft kept across the change replays to an old path once and fails; it expires in 10 minutes. |
| 4.12 | Cookies | `elitea_session`, `elitea_browser_auth`, `__Host-elitea_sealed` and the sign-in attempt cookies, all `Path=/` | No change and no re-sign-in caused by the cookies. |
| 4.13 | Bookmarks, scripts, integrations, docs links in released notes | Held by people | Not found. |
| 4.14 | Conversation cursor scope `base + "/admin"` | Stored in cursors | Stays (a word, not an address). |

## 5. Names that stay

| Name | Reason |
| --- | --- |
| Permission names (`admin.*`, `admin.auth.users`, ...) | Stored in roles, tokens (`admin_scopes`) and grants; the export and the registries use them. |
| Role names (`admin`, `super_admin`, `project_administrator`, ...) and "administrator" for a person | Stored; the epic keeps the word for the person. |
| Stored mode `administration` (`auth.PermissionModeAdministration`, `adminaccess.ModeAdministration`, database rows, request bodies such as `{"mode":"administration"}`, the SCIM binding enum, the MCP tool enum) | Stored; only the URL value changes, through one mapping. |
| Audit event types and the `admin_audit` stream name, signal types | Evidence and receivers key on them. |
| `admin_scopes` (column, body field, and the two `/auth/token/..admin_scopes` paths) | Column of `auth_core__token` since migration 0265. |
| `administration_roles` path segment | Names the kind of role. |
| Old migrations that mention `/api/v2/admin/...` and `internal/api/v2/admin/...` in comments (22 files) | Applied migrations are never edited (checksums). |
| Released upgrade notes under `docs/upgrading/` and the text of earlier what's-new entries | They describe what was true. |
| Operation ids (`listAdminAuthUsers`, `administrationPermissionList`, ...) and Go and TypeScript identifiers | Names inside the code; story 8 at most. |
| Go package path `internal/api/v2/admin` and the 297 files under `internal/api/v2/admin*` | Story 8. |
| `ConsolePath = "/console"` in `internal/api/v2/adminaccess/console.go:46` | Already means "the capability document under the group"; follows the group. |
| Agent and pipeline tab "Admin" (`useApplicationTabs.tsx`, `usePipelineTabs.tsx`) | Not the console **(not verified: what the tab holds)**. |
| "Admin consent URL" (Microsoft) | A Microsoft term. |

## 6. Order of work

The state of main must work after each pull request. The owner asked for one
change and one release, and for no stacks of branches (one PR at a time); the
steps below are therefore one breaking PR plus early PRs that nobody sees.

**Steps that can merge early and change nothing anyone sees**

- A. *One place for each address.* Server: one constant for the console base
  (used by `main.go`, `sealed.go`, `adminplans`, `notices.go`, the mailer) and
  one for the API prefix (used by `audit.go`, `maintenance.go`, `surface.go`,
  `action_rows.go`). Web: one `CONSOLE_BASE_PATH` instead of the seven
  literals; the page title from the product name. Values unchanged. This
  shrinks the breaking PR from "hundreds of literals" to "a few constants".
- B. *The mapping of the URL mode value.* One helper `urlMode -> stored mode`
  that accepts `administration` only, used by every place that compares the
  parameter with the stored mode (finding 2). The breaking PR changes one
  table entry.
- C. *The router-walk tests* of finding 4 and the walk that lists routes with
  the word (the source for gate 1 and for `--routes` of `api-paths.mjs`).
  They pass on today's names.
- D. *The migration* that revokes the old MCP audience is NOT early: it runs
  against `/mcp/admin` today. It belongs to the breaking PR (4.6).
- E. *Scripts*: `survey.mjs`, `api-paths.mjs` (this story) and the
  `apply.mjs` below.

**An early change, visible only to the apps**

- F. *The neutral path for the client operation* (story 3's last part): add
  `GET /security_signals/{signal_id}` (same permission, same answer, its own
  operation id) in a minor contract of the 2.x line, with the v2 lock updated
  and the mobile app moved to it. The path keeps no `admin` or `console` word,
  so it needs no second move. The old path stays until the breaking PR removes
  it. There is no release between: the open branches and the rename ship
  together in 10.0.0 (owner, 2026-12-27). An app that is not updated loses the
  page with the details of a signal until it is updated; the upgrade note of
  the breaking PR says so. "What the breaking PR does to the contract" is
  below, after the steps.

**The breaking step: one PR, one release**

- G. Run `apply.mjs` on a fresh main: API paths, the console address, the MCP
  address, the web base, the generated clients and goldens (with the commands
  of the batch rules), docs section move and link targets, texts, e2e and
  fixtures; flip the table of step B; add the migration of 4.6; add gates 1
  and 2 with their allow-lists; the what's-new entry and the upgrade note.
  It cannot be split: the web build, the server, the generated client and the
  goldens must change together or main does not work between the parts.
- H. New screenshots of the console pages (story 6) need a running stack
  and may follow in the same release.

**Last, optional**

- I. Story 8 (directory moves, `ADMIN_UI_STATIC_DIR`, `admin_ui_config`).
  Directory moves conflict with every web branch; do them after the four
  branches below have merged and while nothing else is open.

### The breaking PR and the client contract

Contract 2.0 is released, and its v2 lock is a promise: within one major, an
operation of the client subset may not be removed (`clientcontract.Compare`,
`CompareLocks` against the base branch). The breaking PR removes
`GET /admin/security_signals/{signal_id}`, which the lock holds. Options:

1. **Recommended: keep major 2, retire the one operation in the open.** Add a
   `retired_operations` list to the lock, each entry with the operation key,
   the contract minor in which it left and the reason; the comparison accepts
   removal of a listed operation only, the minor goes to the next number in
   the spec, the lock and `discovery.ClientContract` (the three statements that
   `TestClientContractVersionAgrees` ties). Installed apps keep working: the
   check they make at connect is the major of `client_contract` in the
   discovery document (`assessDiscovery`, `SUPPORTED_CONTRACT_MAJOR`), and
   `speaksContract(document, major, minor)` for a feature. They never compare
   single operations, so the only effect is the one the owner accepted: the
   signal detail page answers not found until the app is updated. The app that
   moved to the neutral path (step F) is not affected.
2. Major 3.0 with a `v3.lock.json` (the v2 lock stays, per the test's rule that
   a superseded major keeps its lock). Cleaner as a promise, but every
   installed app then reports `contract_unsupported` at connect, which is far
   more than the loss the owner accepted. Not recommended for one operation.

Either way the neutral path must be in the lock of the version that apps
update to before they meet 10.0.0, which is the same 10.0.0 server for an app
updated in the same window; an app that is not updated is the case above.

Two findings from reading the lock and the app: the v2 lock is protected by an
`unreleasedLocks` digest in `contract_test.go` (a lock may be replaced while
its major is unreleased); after contract 2.0 shipped, that exemption must be
gone, and a lock edit for step F is then checked against the base like any
other. And the mobile app in this repository still states
`SUPPORTED_CONTRACT_MAJOR = 1` (`src/api/discovery.ts`) while its generated
client says contract 2.0: the app's move to major 2 is its own story, and the
neutral path is only reachable by an app that speaks 2.

### What must be tested for 8.x to 10.0.0 and 9.0.1 to 10.0.0

Installations on 8.x go straight to 10.0.0, so every migration, setting and
stored value between them meets the rename once. Listed so that the breaking PR
has a test for each:

| # | Test | Why |
| --- | --- | --- |
| T1 | Upgrade a database at the last 8.x and at 9.0.1 to 10.0.0; the server starts, the console loads at `/console`, and a request to `/admin/app` answers not found (no alias). | The address change meets both versions; 8.x may hold console state that 9.0.1 does not. |
| T2 | A role, grant and token created under 8.x or 9.0.1 still work: permission names, `administration_roles`, `admin_scopes` and the stored mode `administration` do not change. | Stored values stay (section 4/5). |
| T3 | A native token of the old MCP audience is refused after the migration of 4.6, and a new sign-in to `/mcp/console` works. | Sessions of both versions hold the old audience. |
| T4 | Break-glass notices created before the upgrade and not yet sent carry the new address when the mail goes out (4.2); mails already sent open not found. | Rows from either version. |
| T5 | The audit export after the upgrade: old rows keep `/api/v2/admin/...`, new rows carry the new route; the role suggestion reads old and new routes for 90 days (4.7). | Hash chain rows cannot change. |
| T6 | The values file of an 8.x installation (the chart renders `ADMIN_UI_STATIC_DIR` and the console variables) renders and starts without a change. | 8.x installations upgrade with their own values. |
| T7 | A client at contract 2.0 (9.0.1 app) connects: discovery is accepted, every operation it uses answers, the signal detail page is the one exception. | Item 1 above. |
| T8 | A client older than contract 2 (8.x app) is refused by discovery as today, with the update message. | Not changed by the rename; the refusal itself is not verified here. |

### `apply.mjs` (written with step E; `scripts/console-rename/apply.mjs`, tested in `scripts/ci/console-rename.test.mjs`)

A pass list that can run again on a moving main; each pass is a search
with a file list and a replacement, idempotent (a second run changes
nothing):

1. API paths in text files: the table of `api-paths.mjs` applied to path keys
   of `v2.yaml`, to string literals in Go, TypeScript and test files, to
   `administration_surface.txt`-like lists. Longest old path first.
2. The console address: `/admin/app` to `/console` in the files of the
   survey rows "web", "server" and "deploy".
3. The MCP address: `/mcp/admin` to `/mcp/console` in the files of its row.
4. Docs: move `docs/admin/` to `docs/console/`; rewrite link targets
   (`](/admin/` to `](/console/`) in the docs and in what's-new entries
   (D7); leave released upgrade notes alone (the exemption list is the file
   list of the last release tag, read with `git ls-tree`, so it needs no
   manual list).
5. Words: only through a reviewed table of keys (i18n) and strings; no free
   replacement of the word "admin".
6. Regeneration: the commands of the batch rules item 5 (oapi-codegen, golden
   updates, `check-generated-client.mjs --write`, `build-route-wiring-map.mjs`,
   `check-spec-examples.mjs`, the client contract v2 lock only).
7. The exceptions: the file of section 5 (names that stay), read by gate 2.

Passes 1 to 4 are in the script and tested on fixture files (boundaries, the
longest path first, a second run changes nothing, history and this inventory
untouched, the section move, a failing table stops it). `--dry-run` lists what
would change. Pass 5 (words) is a reviewed table and is not in the script;
pass 6 is printed as the list of commands to run. Pass 7 (gate 2) is the
breaking PR's own test. The router files (`router.go`) name segments inside
nested `r.Route(...)` calls, not whole paths; they change through the
constants of step A and the `ModeOfURL` entry, not through text.

If a branch is rebased onto the breaking PR, the way is: drop the rename
commit from the branch, rebase, run `apply.mjs` again, commit. The script
decides the text; nobody resolves conflicts by hand.

### Where the rename meets the four open branches

All four were read from their working trees under
`/Users/Alexander_Kharkevich/.claude/jobs/e8149b50/tmp`. None changes
`v2.yaml` or a lock file.

| Branch | State | Where the rename meets it | How |
| --- | --- | --- | --- |
| `feat/admin-assistant` (`wt-m11a`) | 4 commits, 84 files, mostly `services/elitea-main/internal` | 389 added lines name old paths: `router.go`, `testdata/separation_matrix.txt`, tests; two docs pages of the section, an upgrade note | `apply.mjs` passes 1, 4; the matrix is regenerated, not merged by hand |
| `feat/admin-plan-tools` (`wt-m11p`) | 5 commits, 44 files | new tool route constants and 17 added lines in `adminmcp/admin_mcp_not_exposed.txt`; 5 docs pages of the section; three upgrade notes and what's-new text with `(/admin/...)` links | passes 1, 4. Its upgrade notes are not released at the rename, so the exemption by last release tag does not exempt them: the script rewrites them. Whether an unreleased note is rewritten or kept is D7. |
| `feat/console-configuration` (`wt-cfg`) | no commit; 64 changed files in the tree, all under `apps/elitea-web/src/pages/admin` and `i18n/en.json` | the base-path literals in `Configuration*.tsx`, `AdminLayout.tsx`, `router`-near files; new strings that may use "Admin"; story 8 directory move | pass 2; gate 2 will catch new visible words; step A removes most literal clashes |
| `feat/console-tables` (`wt-tbl`) | 10 commits, 42 files in the web app | `pages/admin/*Table.tsx` and `e2e/journeys/admin/admin.app-requests.spec.ts`, `admin.native-clients.spec.ts` (address literals in specs) | pass 2; directory move (story 8) would conflict with all of it, so it goes last |

The branches also add tests with old paths; those are caught by the same
passes. After they merge, run `survey.mjs` and `api-paths.mjs --check`: the
counts of this document are what the script must reduce to zero.

## 7. Corrections for the texts of stories 4781 to 4787

(Not edited; listed for the owner.)

**#4781 (server)**
- Add the prefix lists and the sealed landing to the scope: `audit.go:131`,
  `maintenance.go:141`, `adminsurface/surface.go`, `action_rows.go`,
  `browserauth/sealed.go:79`.
- "Cookie paths and the content security policy follow the new address":
  nothing follows; every cookie is `Path=/` and the policy names no path.
  Replace by a test that says so.
- "Answers like an unknown address": for `/api/v2` say "like any other unknown
  path"; the answer depends on the credential.
- "Helm, compose and native use the new address": the chart has no rule that
  names `/admin`; what changes is `standalone-stack.sh:1100`, `deploy/README.md`
  and comments. The setting `ADMIN_UI_STATIC_DIR` is not an address.
- The upgrade note must say that mails and notices already sent hold the old
  address (4.2, 4.3) and that an operator's proxy, WAF or access policy
  names it.

**#4782 (API and MCP)**
- "152 of 598 paths" is the spec only; the table has 269 rows (at least 85
  routes under `/admin` and one under `/elitea_core` are not in the spec).
  "No path in `v2.yaml` and no registered route" is right; the gate must walk
  the router.
- "38 paths carry the mode value": 19 of them are also under `/admin`; and 21
  routes take the word as the value of `{mode}` or `{scope}`. Add the
  mapping of the URL value to the stored mode and the refusal of the old
  value, with the surface gates of finding 2. This is the main work item.
- Add: the prefix lists (story 2 correction), `workeregress` `HostsPath`, the
  tag `admin` (D5), the 12 tool goldens and the data files of section 2.
- MCP: add the one-time revoke of the old audience (4.6), the mobile
  `devices.ts` label, the discovery path, and the conformance case for the old
  token. The page of connected clients needs the new label.
- Audit and receivers: add that the exported `action` and `http_route` values
  change, and the 90-day read of old routes (4.7).
- Neutral path: name it (`GET /security_signals/{signal_id}`), say it goes in
  a 2.x minor contract (the lock is v2 only), and that the mobile app and
  `contract/README.md` move in that release. Say that `/admin/...` otherwise
  carries no client operation (verified: one in the v2 lock).
- The acceptance "golden files show no difference" for permission names is
  right, but the goldens of routes (matrix, surface, actions) will differ in
  the route column on purpose; say so.

**#4783 (web)**
- The list of visible words is shorter than the story suggests: one key says
  "Admin portal", one says "{{product}} Admin", one "Admin navigation", three
  help-centre sentences, plus the fixed `<title>Elitea AI Admin</title>`
  (which breaks "a client-branded build shows its own name"). Add the
  title.
- Add the seven base-path literals (section 2, story 4) and say they become
  one constant. The story names three files; there are more.
- `adminUiConfig.ts:67` fallback label `'Admin'`.
- Add: `tsconfig.tsbuildinfo` is tracked and holds the old path.
- "No visible text says Admin portal ... in any language": the check is
  per key in 18 files; "Admin" in "Admin Roles", "Admin Task" and "Admin
  consent URL" stays (a role, a record, a Microsoft term).
- Deep links after sign-in: the return target needs no change (no allow-list).

**#4784 (links)**
- A bell notification does not hold the address (4.1): it stays valid. Only a
  mail or an access notice already sent holds the old address.
- Plans: not stored (4.4). Say "built when shown" in the story.
- CLI, Pi extension, desktop and the Rust services hold no address (searched).
  Remove them from the scope, or keep one line "checked, nothing".
- Add the mobile label and `devices.ts`.

**#4785 (docs)**
- "Earlier what's new entries stay as they are" and "no page links the old
  address" conflict: 180 entries link into `/admin/...`. Recommend (D7) that
  only the link targets of what's-new entries are rewritten and the text is
  left; released upgrade notes link nothing into the section and stay whole.
- Add the counts: 387 links inside the section, 93 pages outside, 180 entries,
  the `astro.config.ts` icon key `Admin`, `tier-paths.json` (2 paths), 17
  screenshot files.
- The link check cannot pass on the day the section moves unless the links
  move in the same PR; no redirect exists for the old docs addresses either.
  Say it in the upgrade note (bookmarks to the docs).

**#4786 (tests and gates)**
- Gate 1 must walk the router, not only read the spec (finding 1).
- Gate 2 should read its list of allowed places from the list of section 5.
- Add: the e2e lane filter and the tier paths follow only a directory move
  (story 8); the visual baselines are listed, never recorded; the CI project
  names (`admin-mcp-reads`) are story 8.
- Add the new tests of finding 4 (prefix lists) and the refusal of the old
  mode value for each of the 21 routes.

**#4787 (names inside)**
- Add the two unused variable names in `env-drift-allowlist.txt`, the
  localStorage keys (keep) and the CI project names.
- Order: it should wait until the four open branches have merged; a directory
  move conflicts with every open web change.
- "An installation with its own values file starts without a change": the
  chart renders `ADMIN_UI_STATIC_DIR`; keep the name or read both for one
  release.

**#4671 (epic)**
- "114 web files and 29 server files" is correct (measured: 114 and 29).
- "38 carry the mode value" and "152" are spec counts only; use the table.
- The rule "path values `console`" also reaches 21 routes with `{mode}` or
  `{scope}`, which `v2.yaml` does not show.

## 8. Decisions of the owner (decided 2026-12-27)

All decided: D1 and D3 to D10 as recommended; D2 changed (`/console/capabilities`). The third column is the original recommendation.

| # | Question | Recommendation |
| --- | --- | --- |
| D1 | The URL value of `{mode}` and `{scope}` becomes `console`; the old value `administration` is refused on those routes. | Yes: one mapping helper, a test per route. Otherwise the old value would keep working under the new prefix. |
| D2 | `/admin/console` becomes `/console/capabilities`. | **Decided by the owner (2026-12-27).** |
| D3 | Read old audit routes (90 days) through a translation in the role suggestion. | Yes. It answers no request and can be removed after 90 days. Without it the suggestion is weaker for 90 days. |
| D4 | The neutral client path. | `GET /security_signals/{signal_id}` in a 2.x minor, added before the breaking PR; the old path leaves with it. |
| D5 | Rename the spec tag `admin` (206 operations; directory `generated/admin/`; 146 importers)? | Not in story 3; do it in story 8 with the other names. |
| D6 | `admin_scopes` stays; `administration_roles` stays; `admin_published_agents` becomes `published_agents/console`; `/elitea_core/admin/administration` is removed if nothing calls it. | As written. |
| D7 | What's-new entries and unreleased upgrade notes of the open branches: rewrite link targets only? | Rewrite link targets and nothing else; leave released upgrade notes untouched. |
| D8 | A migration that revokes sessions of the old MCP audience. | Yes (one numbered migration, renumbered at merge). |
| D9 | Several routes of the console namespace are called by every user of the app (finding 7). | Move them with the rename; revisit a neutral home later. |
| D10 | Tab "Admin" of an agent or pipeline. | Keep, after someone confirms what it holds. |

## 9. Not verified

- Which handlers read the `{scope}` value and what they do with
  `administration` (the 21 routes of finding 2). Needs a pass over
  `adminHandler.*`.
- Whether anything outside the tree calls `GET /elitea_core/admin/administration`
  or `workeregress` `HostsPath`.
- Whether clients send `signal.api` with a console route (4.8).
- The content of `pages.settings.security.description` and of the agent tab
  "Admin"; where a "Pi extension" lives (not in `extensions/` or `apps/`).
- Routes that are on neither list (`router.go` has at least three more under
  `/admin` with a static match: `pipeline_schedules/...`,
  `index_schedules/...`, `moderation_status/{mode}/...`). The complete source
  is a `chi.Walk` of the real router; `api-paths.mjs --routes <file>` accepts
  its output.
- Nothing was built, and no stack was run: all of section 4 is from reading
  code and migrations, not from a running installation.
