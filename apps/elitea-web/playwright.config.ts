/**
 * Playwright config (issue #60, unit V1).
 *
 * Projects:
 *   setup         — global setup: OIDC login per persona → saves storageState
 *   chromium      — every journey under e2e/journeys against the real
 *                   stack, chromium
 *   webkit        — the same journeys, webkit (spec §6.2)
 *   platform-flags,
 *   platform-flags-webkit
 *                 — the journeys that WRITE a platform-wide flag, one worker
 *                   each, `testIgnore`d out of chromium/webkit so the sharded
 *                   legs never queue on the platform-flag mutex; see
 *                   `PLATFORM_FLAG_JOURNEYS` below
 *
 * The count is deliberately NOT written here. It was "30" and had drifted:
 * journeys are discovered by the testMatch glob below, so a number in this
 * comment is a second source for one fact and the glob always wins.
 *   chat-stream   — the #284 chat journey, against the FULL standalone stack
 *                   (runtime plane + worker + mock LLM); see that project's
 *                   own note and `scripts/chat-stream-e2e.sh`
 *   index-stream  — the #93 index journey, same stack plus `seed-index`;
 *                   see `scripts/index-stream-e2e.sh`
 *   support-stack — the Support Assistant widget journey, same stack;
 *                   see `scripts/support-e2e.sh`
 *
 * The `setup` project runs once before the browser projects; each browser
 * project depends on it so the storageState files are always fresh.
 *
 * webServer: shells out to e2e-stack.sh up/down so `npx playwright test`
 * works standalone. With `reuseExistingServer: !CI` a developer who already
 * ran `./scripts/e2e-stack.sh up` skips the rebuild.
 */
import { defineConfig, devices } from '@playwright/test';
import path from 'path';
import { fileURLToPath } from 'url';

import { ADMIN_PERSONAS, personaStateFile, type BuiltInAdminRole } from './e2e/fixtures/adminPersonas';
import {
  isLiveToolkitConfigured,
  liveImageModel,
  LIVE_TOOLKIT_IDS,
  type LiveToolkitId,
} from './e2e/live/liveEnv';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

/**
 * Where the per-persona signed-in states live. Overridable because cookies
 * minted against one stack reach every stack: the cookie domain is bare
 * `localhost`, which is PORT-AGNOSTIC, so two concurrent Playwright runs
 * against two local stacks overwrite each other's sessions through this
 * directory and fail each other's requests with 401 mid-run (measured).
 * A run against its own stack sets E2E_STATE_DIR to keep its states private.
 */
const STATE_DIR = process.env['E2E_STATE_DIR'] ?? path.join(__dirname, '.playwright-state');

export const STORAGE_STATE = {
  member: path.join(STATE_DIR, 'member.json'),
  admin: path.join(STATE_DIR, 'admin.json'),
  /**
   * The #284 chat driver. A persona of its own because it OWNS a personal
   * project, and the app selects the signed-in user's personal project over
   * the one `auth.setup.ts` writes to storage — handing member/admin one moves
   * every other journey off project 1 (measured, see the seeder's note).
   */
  chat: path.join(STATE_DIR, 'chat.json'),
  /**
   * The restricted-viewer persona (issue #940 D4/D6): holds project 1's
   * `viewer` role with the two permissions those cases are about
   * (`models.project_context.edit`, `configuration.secrets.secret.create`)
   * revoked — see `scripts/e2e-stack.sh seed`'s own note on why every other
   * persona could not stand in for this one (project 1's per-project grant
   * rows gave `viewer` the same broad permissions as `admin`/`editor`, because
   * nothing had ever assigned a real user that role before).
   */
  viewer: path.join(STATE_DIR, 'viewer.json'),
  /**
   * The built-in role personas (ADR-0059 R3.13a), one per built-in
   * administration role, each holding exactly that role and no project
   * membership: see `e2e/fixtures/adminPersonas.ts`. A persona journey selects
   * one with `test.use({ storageState: STORAGE_STATE.personas.llm_manager })`.
   */
  personas: Object.fromEntries(
    ADMIN_PERSONAS.map((persona) => [persona.role, path.join(STATE_DIR, personaStateFile(persona.role))]),
  ) as Record<BuiltInAdminRole, string>,
};

/**
 * What `scripts/e2e-stack.sh seed` says it wrote into `centry.audit_events`:
 * the row count, the first and last timestamps, and the local day they fall on
 * (issue #214). Journey 29 freezes its browser clock to that day rather than
 * reading the wall clock, so the page's `Today` window and the fixture cannot
 * end up on opposite sides of a midnight.
 *
 * It lives beside the persona storageState because it is the same kind of
 * thing: per-run provisioning output, written by the seed, read by the tests,
 * gitignored, and inside the directory CI mounts into the Playwright container.
 */
export const AUDIT_FIXTURE_ANCHOR = path.join(STATE_DIR, 'audit-fixture.json');

/**
 * What the administration MCP conformance client wrote about the sessions it
 * kept for the browser journey (issue 3819): people, session ids, names and
 * scopes. No credential is in it. It lives beside the persona states because
 * CI mounts this directory into the Playwright container.
 */
export const ADMIN_MCP_EVIDENCE = path.join(STATE_DIR, 'admin-mcp-evidence.json');

/**
 * What the full journey of the conformance client (story 3839) wrote for the
 * browser's approval journey: the provider plan's permission and the built-in
 * roles that hold it, taken from the endpoint's own plan entries golden.
 */
export const ADMIN_MCP_FULL_EVIDENCE = path.join(STATE_DIR, 'admin-mcp-full-evidence.json');

// Default 8082 locally: centry legacy stack occupies 8080; CI sets E2E_PORT=8080.
export const BASE_URL = process.env['PLAYWRIGHT_BASE_URL'] ?? 'http://localhost:8082';

/**
 * The IANA zone EVERY browser context runs in, and the SAME zone
 * `scripts/e2e-stack.sh` computes its fixtures' start of day in (issue #214).
 *
 * Two clocks decide whether a seeded row falls inside a calendar-day filter,
 * and until now nothing made them agree:
 *
 *  - the BROWSER's. The admin Audit Trail opens on a `Today` preset
 *    (`src/pages/admin/auditFormat.ts`), whose `startOfDay` is
 *    `setHours(0,0,0,0)` on a `new Date()` — local midnight, in whatever zone
 *    the runner's OS happens to be in, sent to the server as an instant.
 *  - the DATABASE's. The audit fixture anchors its rows on
 *    `date_trunc('day', now())` so they land inside that window — in whatever
 *    zone the postgres session happens to be in.
 *
 * The two coincided in CI only because both sides inherited UTC by accident. At
 * 00:15 America/New_York they did not: three of the four fixture rows landed on
 * yesterday, and journey 29 failed "element not found" on rows that were
 * plainly in the table. Widening the filter or retrying would each have hidden
 * that. Pinning ONE zone and deriving BOTH day boundaries from it makes them
 * agree by construction, at every time of day.
 *
 * `E2E_TZ` overrides it, and must reach the seed and the browser TOGETHER —
 * `webServer.command` below runs the seed, so one exported variable does both.
 * Set it to a zone whose local time is a few minutes past midnight to run the
 * suite as if it were midnight, without touching any clock:
 *
 *   # at 13:05 UTC, Pacific/Guadalcanal (UTC+11) is 00:05 the next day
 *   E2E_TZ=Pacific/Guadalcanal npx playwright test --project=chromium
 *
 * UTC by default, so CI and every existing local invocation keep the day
 * boundary they already had. The difference is that they now HAVE one, rather
 * than borrowing whatever the runner and the database happened to be set to.
 */
export const E2E_TIMEZONE = process.env['E2E_TZ'] ?? 'UTC';

/*
 * Chromium-only launch flags — applied per project, never in the shared `use:`.
 *
 * They used to sit in the shared block, which handed them to WebKit as well.
 * Linux WebKit refuses to start on an unknown argument:
 *
 *   <launching> …/webkit-2336/pw_run.sh --disable-web-security …
 *   [err] Cannot parse arguments: Unknown option --disable-web-security
 *   Error: browserType.launch: Target page, context or browser has been closed
 *
 * — every webkit test failed at launch, on all three attempts, the first time
 * the suite ran in CI (issue #154). macOS WebKit tolerates the same flags, so
 * the whole webkit project passed locally while being unrunnable on Linux.
 * They are Chromium flags and have never meant anything to WebKit.
 */
/**
 * DeepWiki journeys that need the provider behind the facade. They run in
 * the ordinary chromium/webkit projects — the E2E stack composes the facade
 * under OIDC-only auth since ADR-0023 H0 — AND in the `deepwiki-stack`
 * project against the full standalone stack, which proves the same path
 * under production Form authentication.
 */
const PROVIDER_BACKED_JOURNEYS =
  /journeys\/deepwiki\/deepwiki\.(generation|chat|admission|wiki-query|folder-source|agent-tools|reader-tools)\.spec\.ts/;

/*
 * The admission journey (DWIKI-013) needs a stack that composes a PUBLIC
 * project (ELITEA_AI_PROJECT_ID): the facade registers its provider under it
 * at boot. The E2E stack composes none, by design, so the registrar logs a
 * skip there and the journey would have nothing to look at — it runs in the
 * `deepwiki-stack` project only, against the standalone stack.
 */
const ADMISSION_JOURNEY = /journeys\/deepwiki\/deepwiki\.admission\.spec\.ts/;

/*
 * The wiki_query journey (DWIKI-015) drives the provider through the FACADE
 * over the API — invoke, poll, read the composed objects. It needs the facade,
 * which only the standalone stack composes, and it DELETES a wiki it
 * generates, so it runs in the `deepwiki-stack` project only. On the E2E stack
 * every one of its invokes would answer 503 and the failure would read as a
 * broken family rather than as a stack that has no facade.
 */
const WIKI_QUERY_JOURNEY = /journeys\/deepwiki\/deepwiki\.wiki-query\.spec\.ts/;

/*
 * The agent journey (DWIKI-016) needs the Rust worker, the mock model AND the
 * DeepWiki facade on one stack: an agent's `wikis_query` toolkit runs through
 * the provider bridge (#3992). Only the standalone stack has all three, so it
 * runs in the `deepwiki-stack` project only.
 */
const AGENT_TOOLS_JOURNEY = /journeys\/deepwiki\/deepwiki\.agent-tools\.spec\.ts/;

/*
 * The reader-tools journey (DWIKI-026, issue 3994 R5b) runs the `wikis_query`
 * search tools through the facade from the browser and writes its own wiki
 * versions into toolkit 9003: the standalone stack only, like the agent
 * journey above.
 */
const READER_TOOLS_JOURNEY = /journeys\/deepwiki\/deepwiki\.reader-tools\.spec\.ts/;

/*
 * The real-engine journey (DWIKI-014) drives the native analysis engine —
 * clone, index, plan, write — behind the Go host, on the standalone stack
 * with deploy/docker-compose.deepwiki-native-real-engine.yml applied
 * (scripts/deepwiki-real-engine.sh). Minutes long and image-heavy, so it has
 * its own project and no other project picks it up.
 */
const REAL_ENGINE_JOURNEY = /journeys\/deepwiki\/deepwiki\.real-engine\.spec\.ts/;

/*
 * The Support Assistant journeys — the first E2E coverage of the in-app
 * widget itself (`admin/admin.features.spec.ts` only ever drove its ADMIN
 * section). A real turn is an agent execution, so they need the FULL
 * standalone stack the same way `chat-stream` does; they run in the
 * `support-stack` project only, against that stack
 * (`scripts/support-e2e.sh`).
 *
 * Matches `support.spec.ts` (the original file), `support.auto-enroll.
 * spec.ts` (issue #940 D2 — a brand-new, never-before-seen user's first
 * contact; that "send a message" step is a real Predict call, same as
 * `support.spec.ts`'s test 2), and the two #939 group-7 files —
 * `support.conversation.spec.ts` (a real turn: which agent answered, what the
 * client sent, what the composer does while it waits) and
 * `support.api-scoping.spec.ts` (no turn, but every route it calls is refused
 * unless the assistant is READY, which is the platform-wide switch this stack
 * owns for the length of a run).
 *
 * It does NOT match `support.entrypoints.spec.ts` or
 * `support.widget.spec.ts`, which run in the ordinary `chromium`/`webkit`
 * projects — see those files' own headers for why they do not need this
 * stack.
 */
const SUPPORT_JOURNEY =
  /journeys\/support\/support\.(?:auto-enroll\.|conversation\.|api-scoping\.)?spec\.ts/;

/*
 * The one journey that needs the shared project to hold NO toolkits: J17.1,
 * the empty-list redirect (`journeys/toolkits/toolkits.emptyList.spec.ts`).
 *
 * `fullyParallel` and a shared project 1 mean that emptiness is not a state
 * this journey can wait for — `toolkits.catalogue.spec.ts` alone holds one
 * toolkit per served category for the length of an eleven-minute test, and
 * the journey reported `expect(received).toBe(0)` received 8. It is ORDER
 * that makes the precondition true, so the file runs in its own project and
 * both engine projects depend on it: after `setup`, before the first journey
 * that can create a toolkit. See the file's own header.
 */
const EMPTY_TOOLKIT_LIST_JOURNEY = /journeys\/toolkits\/toolkits\.emptyList\.spec\.ts/;

/*
 * The fixture self-tests (API-FX1..4), and why they run as a TEARDOWN.
 *
 * API-FX3 calls `sweepAutotestEntities`, which deletes every `autotest_`
 * conversation, agent and pipeline in the shared project. That is the claim
 * it is about — a cleanup that reports success and deletes nothing is the
 * failure `admin.app-requests.spec.ts` (#544) and `toolkits.emptyList.spec.ts`
 * were both eventually rewritten for — and it is also, run at the wrong
 * moment, a way to destroy every sibling journey's rows mid-flight.
 *
 * It first ran in an ordering project that both engines DEPENDED on, before
 * the first journey that can create a row. That gave the isolation and cost
 * far too much: a dependency's failure SKIPS its dependents, so one failing
 * assertion in this file reported `308 did not run` and the whole browser
 * suite went unmeasured (measured on b705c058). A self-test that can take the
 * suite down with it is a worse trade than the leftovers it cleans up.
 *
 * So it is `setup`'s `teardown` instead. Playwright runs a teardown project
 * after its parent AND after every project that depends on the parent has
 * finished — which is every browser project here — so the isolation is
 * stronger than before (nothing is still running, rather than nothing has
 * started yet) and NOTHING depends on it, so its failure reports itself and
 * skips nobody. Running last also means the sweep meets the rows the whole
 * run left behind, which is the state a cleanup is actually for.
 *
 * It therefore carries no `dependencies` of its own: naming `setup` there
 * while being `setup`'s teardown is a cycle.
 */
const FIXTURE_ISOLATION_JOURNEY = /journeys\/api\/api\.fixture-isolation\.spec\.ts/;

/*
 * ── THE PLATFORM-FLAG WRITERS, AND WHY THEY LEFT THE SHARDED PROJECTS ─────
 *
 * Every spec named below takes `withPlatformFlagLock` (e2e/fixtures/
 * platformFlags.ts) — a PLATFORM-WIDE mutex, because the rows it writes
 * (`mcp_enabled`, `support_assistant_enabled`, the branding pack, the
 * guardrail maps, the Help Center cards, the publishing guardrails) are one
 * row for the whole deployment. While one of them is inside its window the
 * platform IS changed, for every other worker as well.
 *
 * `fullyParallel: true` + `workers: 4` put those writers on four workers that
 * then queue for one lock, and every journey added to the set lengthened the
 * queue. Two failure shapes came out of it, and BOTH were read as product
 * defects on PR #947 and #957:
 *
 *  - starvation: the slowest writer on the shard exceeds any fixed budget.
 *    Raising the per-test timeout to the lock's documented worst case
 *    (210 s, set in each spec) moved the boundary and did not remove it.
 *  - MUTUAL EXCLUSION ACTUALLY BREAKING. Measured on run 35278339078,
 *    `E2E (webkit-1of2)`, 44 s into the run: ELITEA-0017 wrote "Block Agent
 *    Publishing" on, reloaded, and found it OFF —
 *    `expect(locator).toBeChecked() … Received: unchecked`, raised INSIDE
 *    `withPlatformFlagLock`. A queue cannot produce that; only a second
 *    writer inside the window can, and the lock has two ways to hand one out
 *    (a beat that went stale while a holder's `onLastExit` was still writing
 *    the flags back, and the `WAIT_LIMIT_MS` break a waiter takes at the
 *    outer bound). The same run marked J38e, ELITEA-0029+0031 and one
 *    unrelated journey flaky.
 *
 * The lock is still the right object — a local full-suite run has readers in
 * `chromium`/`webkit` and writers here, on one machine, and that is exactly
 * what it is for. What is wrong is making CI depend on it under load. These
 * projects run the writers with `workers: 1`, so on a CI leg there is never a
 * second writer to exclude: the lock is taken uncontended and the two shapes
 * above cannot occur.
 *
 * THE READERS STAY. `readsPlatformFlags` (mcps.oauth, mcps.secret-field,
 * toolkits.aha/catalogue/emptyList/lifecycle) takes the SHARED side, which
 * never waits for another reader and only waits when a WRITER is held. With
 * every writer moved out of the sharded projects, and each CI leg running one
 * project on its own runner (the lock lives in `tmpdir()`, so a leg's lock
 * directory is its own), no writer is ever held while those legs run: the
 * read side costs one `stat` and one file. Moving them here too would only
 * re-serialise six files for a lock nobody takes.
 *
 * ONE PROJECT PER ENGINE, and they are run by SEPARATE CI legs on purpose.
 * Per-project `workers` caps a project, not the run: named in one command
 * (`--project=platform-flags --project=platform-flags-webkit`) the two would
 * get one worker EACH and contend over the same lock directory again, which
 * is the thing this whole arrangement removes. `.github/workflows/
 * ci-web-e2e.yml` gives each its own matrix leg, and
 * `scripts/e2e-journey-shape.test.mjs` rule 9 asserts that both are wired.
 *
 * The list is the gate's input as well as the config's: rule 9 scans every
 * journey spec for `withPlatformFlagLock(` and fails when one is not matched
 * here, so a new flag-writing journey cannot land in a sharded project by
 * default.
 */
/*
 * ── THE SEALED BREAK-GLASS JOURNEY (ADR-0059 R2.7c, #2601) ───────────────
 *
 * It signs in with a sealed credential while the identity provider is
 * STOPPED. So it cannot run beside the other journeys (every OIDC sign-in
 * would fail while it runs), and it cannot prepare itself: in CI the suite
 * runs in a container with no container runtime, and the credential is
 * issued in the Main container, the operator path. `scripts/e2e-stack.sh
 * sealed-break-glass -- <playwright command>` issues it, stops oidc-mock,
 * runs the command with this project, checks the database and starts
 * oidc-mock again in an EXIT trap. ci-web-e2e.yml runs it on the smoke leg,
 * after the leg's own run. Both engine projects ignore the spec, so nothing
 * runs it without the verb.
 */
const SEALED_BREAK_GLASS_JOURNEY = /journeys\/admin\/break-glass\.sealed\.spec\.ts/;

/**
 * The SAML journeys (issue 3459): an ordinary SAML sign-in through the
 * `saml-idp` mock, and a break-glass start whose re-authentication is a
 * SAML ForceAuthn sign-in. They need the mock running and elitea-main with
 * secure cookies (the SAML request cookie is SameSite=None), which only
 * `scripts/e2e-stack.sh saml -- <playwright command>` arranges: it starts
 * the mock, recreates elitea-main with E2E_COOKIE_SECURE=true, runs the
 * command with the `saml` project, checks the person's session rows in the
 * database and recreates elitea-main as it was in an EXIT trap.
 * ci-web-e2e.yml runs it on the smoke leg after the sealed journey. Both
 * engine projects ignore the directory, so nothing runs it without the verb.
 */
/**
 * The approval of a critical plan with a real fresh sign-in (issues 3836, 3837),
 * and the same for every built-in role that may plan a provider (story 3839):
 * they turn `critical_in_client` on while they plan and apply, so no other
 * journey may plan then. Both engine projects ignore them; the `agent-approval`
 * project runs them alone, after the leg's own run.
 */
const AGENT_APPROVAL_JOURNEY = /journeys\/admin\/admin\.agent-(plan-approval\.real|mcp-full)\.spec\.ts/;

const SAML_JOURNEYS = /journeys\/admin\/saml\/.+\.spec\.ts/;

/**
 * The browser half of the administration MCP conformance run (ADR-0064 M0.10,
 * issue 3819). The Go client in `conformance/adminmcp` signs in as every
 * built-in role, reads, and keeps one session per person; this journey reads
 * what it wrote (`ADMIN_MCP_EVIDENCE`) and shows those sessions in the
 * administrator's drawer and the agent rows in the Audit Trail. Without the
 * evidence there is nothing to show, so no engine project runs it: ci-web-e2e.yml
 * runs the Go client, then this project, on the smoke leg.
 *
 * The writes journey (issue 3828) is in the same project: the person confirms a
 * plan, enters a key and applies a plan on the pages of the console, and the
 * Go client's own write journeys, which run before it, drive the same routes.
 */
const ADMIN_MCP_READS_JOURNEY = /journeys\/admin\/admin\.agent-mcp-(reads|writes)\.spec\.ts/;

const PLATFORM_FLAG_JOURNEYS = [
  /journeys\/admin\/admin\.agent-publishing-guardrails\.spec\.ts/,
  /journeys\/admin\/admin\.branding\.spec\.ts/,
  /journeys\/admin\/admin\.features\.spec\.ts/,
  /journeys\/admin\/admin\.guardrails\.spec\.ts/,
  /journeys\/admin\/admin\.platform-texts\.spec\.ts/,
  /journeys\/admin\/admin\.project-siem-export\.spec\.ts/,
  /journeys\/admin\/admin\.resources-help-center\.spec\.ts/,
  /journeys\/shell\/shell\.resources-version-info\.spec\.ts/,
  /journeys\/support\/support\.entrypoints\.spec\.ts/,
  /journeys\/support\/support\.widget\.spec\.ts/,
];
/*
 * THE INVENTORY JOURNEYS (journeys/inventory, INV-001..010) HAVE NO CONSTANT
 * HERE, AND THAT IS THE DECISION.
 *
 * They are picked up by the `journeys/.+\.spec\.ts` glob into chromium and
 * webkit, and they run against the E2E STACK ONLY. That stack's
 * `elitea-inventory` service is the Go subapp host with
 * `ELITEA_INVENTORY_RUNNER=fixture`, whose canned graph
 * (services/elitea-subapp-host/internal/apps/inventory/run/fixture.go) holds
 * six entities and five relations — the data every one of those journeys
 * asserts on.
 *
 * There is NO `inventory-stack` project against the standalone stack, the
 * way DeepWiki has `deepwiki-stack`. The standalone stack reaches Inventory
 * through the Rust engine sidecar's fixture runner
 * (services/elitea-inventory-engine/src/fixture.rs; the retired Python one
 * answered an EMPTY graph). The Rust runner replays the same canned graph and
 * is held to the same conformance goldens as the Go runner, but these
 * journeys have not been run against it, so no project claims they pass
 * there. Nothing is added to `testIgnore` either: the journeys belong in the
 * projects that CAN answer them, and excluding them from anywhere would only
 * hide that they ran.
 */

/*
 * ── THE LIVE LANES (e2e/live) ─────────────────────────────────────────────
 *
 * Two projects whose journeys need something no stack in this repository can
 * fake: a real toolkit credential, or a real image-capable model. They exist
 * so the legacy public suite's credential-bound cases are REUSED rather than
 * dropped — see `e2e/live/README.md` for the whole variable contract.
 *
 * THE GATE IS `testIgnore`, computed at config load, and that is the same
 * mechanic `chromium`/`webkit` use below to keep the stack-gated DeepWiki and
 * Support journeys out of themselves. A spec whose variables are absent is
 * ignored, so the project lists ZERO tests rather than listing a test that
 * would fail for want of a secret. There is deliberately no `test.skip`
 * anywhere under `e2e/live`: a skip is reported as a pass-shaped row, and a
 * lane that claims coverage it did not take is the one failure mode these
 * journeys were written to avoid.
 *
 * The observable contract, asserted by
 * `scripts/e2e-journey-shape.test.mjs`'s rule 5 and by the CI job:
 *
 *   with no E2E_LIVE_* set  ->  both projects list 0 tests
 *   with a provider set     ->  that provider's spec, and no other
 *
 * `--project=image-live` with no model therefore ends on Playwright's own
 * "no tests found" error and a non-zero exit, which is the loud failure the
 * lane owes rather than a silent green.
 *
 * Both need the FULL standalone stack with a real model — the
 * `chat-stream-real` shape — because every journey drives a real turn. They
 * run through `scripts/chat-stream-e2e.sh`, which forwards every `E2E_LIVE_*`
 * variable into the Playwright container.
 */
const LIVE_TOOLKIT_SPECS: Record<LiveToolkitId, RegExp> = {
  github: /live\/toolkits\.github\.spec\.ts/,
  jira: /live\/toolkits\.jira\.spec\.ts/,
  gitlab: /live\/toolkits\.gitlab\.spec\.ts/,
  bitbucket: /live\/toolkits\.bitbucket\.spec\.ts/,
  confluence: /live\/toolkits\.confluence\.spec\.ts/,
  aha: /live\/toolkits\.aha\.spec\.ts/,
  sharepoint: /live\/toolkits\.sharepoint\.spec\.ts/,
};

/** Both GitHub-gated: the two legacy agent files use a GitHub toolkit. */
const LIVE_AGENT_SPEC = /live\/toolkits\.agent\.spec\.ts/;
/** Jira-gated, as the legacy indicator file is. */
const LIVE_INDICATORS_SPEC = /live\/toolkits\.indicators\.spec\.ts/;
const LIVE_IMAGE_SPECS = /live\/image\..+\.spec\.ts/;

/** Every live toolkit spec whose provider this machine cannot drive. */
function unconfiguredLiveToolkitSpecs(): RegExp[] {
  const ignored: RegExp[] = [];
  for (const id of LIVE_TOOLKIT_IDS) {
    if (!isLiveToolkitConfigured(id)) ignored.push(LIVE_TOOLKIT_SPECS[id]);
  }
  if (!isLiveToolkitConfigured('github')) ignored.push(LIVE_AGENT_SPEC);
  if (!isLiveToolkitConfigured('jira')) ignored.push(LIVE_INDICATORS_SPEC);
  return ignored;
}

/**
 * E2E_TIMEOUT_SCALE multiplies the per-test timeout (Playwright's 30 s
 * default, and so test.slow()'s 90 s). It is 1 unless a lane sets it, and a
 * lane that sets it says why in its workflow: today only the native legs
 * (ci-web-e2e-native.yml), whose runner is a CPU-quota'd slice of a shared
 * node. Expect and action timeouts written in a spec are not scaled. A value
 * outside 1..3 is a mistake, not a tuning, and fails the run.
 */
const E2E_TIMEOUT_SCALE = (() => {
  const raw = process.env['E2E_TIMEOUT_SCALE'];
  if (raw === undefined || raw === '') return 1;
  const scale = Number(raw);
  if (!Number.isFinite(scale) || scale < 1 || scale > 3) {
    throw new Error(`E2E_TIMEOUT_SCALE=${raw}: want a number from 1 to 3`);
  }
  return scale;
})();

const CHROMIUM_LAUNCH_OPTIONS = {
  args: ['--disable-web-security', '--allow-insecure-localhost', '--no-sandbox'],
};

/**
 * The journey projects (chromium, webkit and their platform-flags siblings) run with the
 * browser's reduced-motion preference on, which the app's theme honours for every MUI
 * transition (`motion: { reducedMotion: 'system' }` in shared/brand/buildTheme.ts): a menu,
 * popover or dialog is at its final place from its first paint. Without it a click could land
 * mid-transition on the CPU-quota'd pool: Playwright's stable check passed before a menu's
 * grow-in started, the item moved between mousedown and mouseup, and no click fired (native run
 * 44917909298, J16: "Decision" focused, no node added). The journeys test behaviour, not motion.
 * The visual project keeps the default preference, so its baselines are unchanged.
 */
const JOURNEY_MOTION = { reducedMotion: 'reduce' } as const;

export default defineConfig({
  testDir: './e2e',
  fullyParallel: true,
  timeout: Math.round(30_000 * E2E_TIMEOUT_SCALE),
  forbidOnly: !!process.env['CI'],
  retries: process.env['CI'] ? 2 : 0,
  workers: process.env['CI'] ? 4 : undefined,
  reporter: process.env['CI']
    ? [['github'], ['html', { open: 'never' }]]
    : [['list'], ['html', { open: 'never' }]],

  use: {
    baseURL: BASE_URL,
    // Shared, not per-project: every project drives the same seeded stack, so
    // every project must read the same day boundary out of it. See E2E_TIMEZONE.
    timezoneId: E2E_TIMEZONE,
    // Trace on retry so failures in CI have full context.
    trace: 'on-first-retry',
    screenshot: 'only-on-failure',
    video: 'retain-on-failure',
  },

  projects: [
    // ── Auth setup — runs before any browser project ──────────────────────
    /*
     * `fullyParallel: false`: THE THREE SIGN-INS COMPETE FOR ONE SERVER-SIDE
     * RESOURCE, so they may not run at the same time.
     *
     * Every sign-in starts the caller's personal project
     * (`ensurePersonalProject`, services/elitea-main/internal/api/v2/auth/
     * signin.go). The provisioner runs ONE attempt at a time
     * (`maxConcurrentProvisions = 1`, internal/application/personalproject/
     * ensurer.go) and, when that single slot is taken, it DROPS the attempt
     * instead of queueing it — safe for a browser, which polls
     * `/social/author` until the id arrives, and NOT safe here, because for
     * these two personas that poll never asks again: `resolvePersonalProjectID`
     * falls back to "the lowest-id project the user holds a role in", which is
     * the seeded project 1, and a non-empty answer stops `GET /social/author`
     * from re-arming the provisioner. The persona that lost the race therefore
     * has no personal project for the WHOLE run.
     *
     * Under the top-level `fullyParallel: true` the three tests below went to
     * three workers, so which persona won was decided by worker scheduling and
     * held for the rest of the run. That is the two stable states issue #839
     * describes: the rail on every list page shows "Trending Authors" when the
     * member persona owns a personal project and its own author card when
     * `personal_project_id` collapses onto the selected project 1, and the
     * admin budgets table gains or loses that persona's "Personal project"
     * row. Both states are self-consistent, so a re-recorded baseline is
     * simply the state of the run that recorded it.
     *
     * Sequential, plus the per-persona wait `auth.setup.ts` now makes, means
     * each sign-in finds the slot free — so EVERY persona ends the setup owning
     * a personal project, which is what the product promises a signed-in user.
     */
    {
      name: 'setup',
      testMatch: /auth\.setup\.ts/,
      fullyParallel: false,
      // The fixture self-tests, AFTER every project that depends on this one.
      // See `FIXTURE_ISOLATION_JOURNEY` above for why they are a teardown and
      // not a dependency.
      teardown: 'fixtures-sweep',
      use: { ...devices['Desktop Chrome'], launchOptions: CHROMIUM_LAUNCH_OPTIONS },
    },

    /*
     * ── toolkits-empty — the empty-list redirect, before anything seeds ────
     *
     * Ordering IS this journey's fixture: it asserts that the shared project
     * holds no toolkits and that the app redirects because of it, and every
     * other toolkit/MCP journey creates rows in that project. Running it as a
     * dependency of both engine projects is what gives it the state it is
     * about — it runs after `setup` and before the first sibling starts, and
     * it creates nothing, so the stack it hands on is the one it found.
     *
     * Chromium only: a redirect driven by a JSON count is not a rasteriser
     * question, and a second engine would only widen the serial section every
     * other journey waits behind.
     */
    {
      name: 'toolkits-empty',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.member,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: EMPTY_TOOLKIT_LIST_JOURNEY,
    },

    /*
     * ── fixtures-sweep — the fixture self-tests, after everything else ─────
     *
     * `setup`'s teardown; see `FIXTURE_ISOLATION_JOURNEY` above. Serial,
     * because API-FX3's sweep would otherwise take the rows API-FX1/2/4 are
     * holding; chromium only, because none of the four opens a page. No
     * `dependencies`: it is the teardown OF `setup`, and naming it there
     * would be a cycle.
     *
     * `retries: 0` on purpose. A retried sweep would run the destructive half
     * three times and report the third attempt, which is not what a cleanup
     * self-test should say — it either did the work or it did not.
     */
    {
      name: 'fixtures-sweep',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.admin,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      testMatch: FIXTURE_ISOLATION_JOURNEY,
      fullyParallel: false,
      retries: 0,
    },

    // ── chromium ──────────────────────────────────────────────────────────
    {
      name: 'chromium',
      testIgnore: [
        ADMISSION_JOURNEY,
        REAL_ENGINE_JOURNEY,
        WIKI_QUERY_JOURNEY,
        AGENT_TOOLS_JOURNEY,
        READER_TOOLS_JOURNEY,
        SUPPORT_JOURNEY,
        EMPTY_TOOLKIT_LIST_JOURNEY,
        FIXTURE_ISOLATION_JOURNEY,
        SEALED_BREAK_GLASS_JOURNEY,
        SAML_JOURNEYS,
        ADMIN_MCP_READS_JOURNEY,
        AGENT_APPROVAL_JOURNEY,
        ...PLATFORM_FLAG_JOURNEYS,
      ],
      use: {
        ...devices['Desktop Chrome'],
        ...JOURNEY_MOTION,
        storageState: STORAGE_STATE.member,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup', 'toolkits-empty'],
      testMatch: /journeys\/.+\.spec\.ts/,
    },

    // ── webkit (spec §6.2: "chromium + webkit") ───────────────────────────
    {
      name: 'webkit',
      testIgnore: [
        ADMISSION_JOURNEY,
        REAL_ENGINE_JOURNEY,
        WIKI_QUERY_JOURNEY,
        AGENT_TOOLS_JOURNEY,
        READER_TOOLS_JOURNEY,
        SUPPORT_JOURNEY,
        EMPTY_TOOLKIT_LIST_JOURNEY,
        FIXTURE_ISOLATION_JOURNEY,
        SEALED_BREAK_GLASS_JOURNEY,
        SAML_JOURNEYS,
        ADMIN_MCP_READS_JOURNEY,
        AGENT_APPROVAL_JOURNEY,
        ...PLATFORM_FLAG_JOURNEYS,
      ],
      use: {
        ...devices['Desktop Safari'],
        ...JOURNEY_MOTION,
        storageState: STORAGE_STATE.member,
      },
      dependencies: ['setup', 'toolkits-empty'],
      testMatch: /journeys\/.+\.spec\.ts/,
    },

    /*
     * ── platform-flags / platform-flags-webkit ────────────────────────────
     *
     * The journeys that WRITE a platform-wide flag, one worker, one engine
     * per project. See `PLATFORM_FLAG_JOURNEYS` above for the measurement
     * that put them here and for why the readers stayed behind.
     *
     * `workers: 1` IS THE MECHANISM, and `fullyParallel: false` alone is not:
     * without a worker cap Playwright puts every FILE on its own worker and
     * seven files then queue for one lock exactly as before. The same
     * distinction is drawn on the `chat-stream` project below, which buys it
     * with `--workers=1` on the command line because a per-project cap did
     * not exist when it was written; `testProject.workers` (Playwright
     * 1.62.1) caps THIS project without touching the sharded ones, so the
     * cap lives in the config where the reason for it is.
     *
     * `fullyParallel: false` is kept for the files that are `serial` at file
     * level (support.widget, support.entrypoints): it keeps a file's tests
     * together in one worker in declaration order, which is the shape their
     * headers describe. It does NOT put the other five files into serial
     * mode, so a failure here still reports every test after it — the #539
     * property `scripts/e2e-journey-shape.test.mjs` rule 1 exists to hold.
     *
     * `storageState` is the member state, the same default the engine
     * projects carry: seven of the eight files call `.use({ storageState:
     * STORAGE_STATE.admin })` themselves, and `admin.guardrails.spec.ts`
     * drives the API as the project default. Changing the default here would
     * silently re-authenticate that one file.
     */
    {
      name: 'platform-flags',
      use: {
        ...devices['Desktop Chrome'],
        ...JOURNEY_MOTION,
        storageState: STORAGE_STATE.member,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup', 'toolkits-empty'],
      testMatch: PLATFORM_FLAG_JOURNEYS,
      workers: 1,
      fullyParallel: false,
    },

    {
      name: 'platform-flags-webkit',
      use: {
        ...devices['Desktop Safari'],
        ...JOURNEY_MOTION,
        storageState: STORAGE_STATE.member,
      },
      dependencies: ['setup', 'toolkits-empty'],
      testMatch: PLATFORM_FLAG_JOURNEYS,
      workers: 1,
      fullyParallel: false,
    },

    /*
     * ── agent-approval (issues 3836, 3837) ────────────────────────────────
     *
     * One journey, Chromium, one worker: it turns `critical_in_client` on for
     * its length, which the console-path journeys of the engine projects must
     * not see. Both engine projects ignore it; ci-web-e2e.yml runs this
     * project on the smoke leg AFTER the leg's own run, so nothing else plans
     * on that stack then. No `dependencies` and no storage state: the journey
     * signs itself in, and the `setup` states of the leg are already saved.
     */
    {
      name: 'agent-approval',
      use: {
        ...devices['Desktop Chrome'],
        ...JOURNEY_MOTION,
        storageState: { cookies: [], origins: [] },
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      testMatch: AGENT_APPROVAL_JOURNEY,
      workers: 1,
      fullyParallel: false,
    },

    /*
     * ── sealed-break-glass (ADR-0059 R2.7c) ───────────────────────────────
     *
     * Only through `scripts/e2e-stack.sh sealed-break-glass` (see
     * SEALED_BREAK_GLASS_JOURNEY above). No `dependencies`: `setup` signs
     * in through the identity provider, which is stopped. No storage state:
     * the journey starts signed out, as a person whose provider is down.
     * Chromium only: the sealed cookie is `__Host-` and Secure, and the stack
     * serves http://localhost, which Chromium treats as a secure origin and
     * WebKit does not. `retries: 0`: a credential works once, so a retry
     * could only fail.
     */
    {
      name: 'sealed-break-glass',
      use: {
        ...devices['Desktop Chrome'],
        ...JOURNEY_MOTION,
        storageState: { cookies: [], origins: [] },
        // Not CHROMIUM_LAUNCH_OPTIONS: --disable-web-security would weaken
        // the same-origin rules the page's form and cookie depend on.
        launchOptions: { args: ['--no-sandbox'] },
        // No artifact may hold the credential: a trace records the typed
        // value. The field is a password field, so screenshots and video show
        // dots; they stay for a failure's diagnosis. The HTML report titles
        // each fill with its value, so CI runs this project with the list
        // reporter only (ci-web-e2e.yml; shape rule 11 holds it).
        trace: 'off',
      },
      testMatch: SEALED_BREAK_GLASS_JOURNEY,
      retries: 0,
      workers: 1,
    },

    /*
     * ── saml (issue 3459) ──────────────────────────────────────────────────
     *
     * Only through `scripts/e2e-stack.sh saml` (see SAML_JOURNEYS above).
     * No `dependencies`: the verb runs after the leg's own run, whose
     * `setup` already saved the persona states the journeys read (the
     * global administrator registers the provider, the platform
     * administrator approves). Chromium only: the SAML request cookie is
     * Secure, and the stack serves http://localhost, which Chromium treats
     * as a secure origin and WebKit does not. One worker: the journeys
     * share the one SAML provider row. `retries: 0`: a retry would sign
     * the person in again (a second session row) and meet the approved
     * request the failed attempt left, so it could only fail and hide the
     * first failure.
     */
    {
      name: 'saml',
      use: {
        ...devices['Desktop Chrome'],
        ...JOURNEY_MOTION,
        storageState: { cookies: [], origins: [] },
        // Not CHROMIUM_LAUNCH_OPTIONS: --disable-web-security would weaken
        // the cross-site cookie rules the ACS hop exists for.
        launchOptions: { args: ['--no-sandbox'] },
      },
      testMatch: SAML_JOURNEYS,
      retries: 0,
      workers: 1,
      fullyParallel: false,
    },

    /*
     * ── admin-mcp-reads (issue 3819) ───────────────────────────────────────
     *
     * Only after the Go client of `conformance/adminmcp` (see
     * ADMIN_MCP_READS_JOURNEY above). No `dependencies`: the leg's own run
     * already saved the states it reads. Chromium only, one worker, no
     * retries: the journey ends the sessions the client kept, so a second
     * attempt would find nothing to show and hide the first failure.
     */
    {
      name: 'admin-mcp-reads',
      use: {
        ...devices['Desktop Chrome'],
        ...JOURNEY_MOTION,
        storageState: STORAGE_STATE.admin,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      testMatch: ADMIN_MCP_READS_JOURNEY,
      retries: 0,
      workers: 1,
      fullyParallel: false,
    },

    /*
     * ── visual (release tags only, via `--grep @visual`) ───────────────────
     *
     * Its own project because the journey projects match `journeys/**` only —
     * `e2e/visual/**` was invisible to them, and `--grep @visual` reported
     * "No tests found" while looking like a suite that simply had nothing to
     * report.
     *
     * Chromium ONLY, deliberately: a baseline is valid for exactly one
     * rasteriser, and running webkit against chromium's PNGs would diff every
     * screen for reasons unrelated to the UI. Adding webkit means a second set
     * of baselines, not a second project against the same set.
     */
    {
      name: 'visual',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.member,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
        // Pinned so a snapshot's geometry never depends on the runner's
        // defaults. Matches the 1602x848 CSS geometry of the production
        // reference set in parity/screenshot-index.json.
        viewport: { width: 1602, height: 848 },
        deviceScaleFactor: 2,
      },
      dependencies: ['setup'],
      testMatch: /visual\/.+\.spec\.ts/,
    },

    /*
     * ── chat-stream (#284) — the chat definition-of-done journey ───────────
     *
     * Its own project because it is the one journey that cannot run against
     * `docker-compose.e2e-standalone.yml`: an agent turn needs the runtime
     * plane, the worker and a model backend, none of which that stack has.
     * `scripts/chat-stream-e2e.sh` brings up the FULL standalone stack and
     * points this project at it, so it never runs by accident against a stack
     * that would fail it for the wrong reason.
     *
     * Chromium only: this asserts a transport and a render, not a rasteriser,
     * and a second engine would double the stack time for no new signal.
     */
    {
      /**
       * The DeepWiki journeys that need the PROVIDER: generation, chat,
       * delete-after-generation. They run against the FULL standalone stack
       * (scripts/deepwiki-e2e.sh), the only stack where the facade can be
       * composed — it needs production Form authentication, which the E2E
       * stack's OIDC-only mode does not have. Serial: they share toolkit 9002.
       */
      name: 'deepwiki-stack',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.member,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: PROVIDER_BACKED_JOURNEYS,
      fullyParallel: false,
    },
    {
      /**
       * The Support Assistant journey (`e2e/journeys/support/support.spec.ts`)
       * — the first E2E coverage that opens the in-app widget rather than
       * only its admin section. A real turn needs an agent to answer, which
       * needs the FULL standalone stack the same way `chat-stream` does.
       *
       * `storageState: STORAGE_STATE.admin`: the seeding needs an admin
       * session (create the agent, PUT the admin Features section for
       * `support_assistant`), and the same session then opens the widget as
       * an ordinary authenticated user — the support project enrols any
       * caller as a viewer on first use, admin included, so one persona
       * covers both jobs.
       *
       * `fullyParallel: false`: the file's three tests share state across
       * the run (a conversation started in test 2 is read back in test 3)
       * and a platform-wide admin section (test 1 must run BEFORE test 2
       * turns the switch on). The top-level `fullyParallel: true` would
       * otherwise let Playwright run them out of order or in different
       * workers.
       */
      name: 'support-stack',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.admin,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: SUPPORT_JOURNEY,
      fullyParallel: false,
    },
    {
      /**
       * DWIKI-014: the REAL engine, end to end (scripts/deepwiki-real-engine.sh).
       * Serial and alone: one generation is minutes of clone/index/write.
       */
      name: 'deepwiki-real-engine',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.member,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: REAL_ENGINE_JOURNEY,
      fullyParallel: false,
      retries: 0,
    },
    {
      name: 'chat-stream',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.chat,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      // Pinned to `chat.*` rather than all of `streaming/**`: this directory now
      // holds two journeys with DIFFERENT seeding needs, and a broad match here
      // would hand the index journey to a runner that never ran `seed-index`.
      // observability/chat-trace.spec.ts (ADR-0058 E8.21) is the browser-to-
      // provider trace journey: it needs this stack's turn and the CI trace
      // recorder scripts/chat-stream-e2e.sh adds to it.
      testMatch: [/streaming\/chat\..+\.spec\.ts/, /observability\/chat-trace\.spec\.ts/],
      /*
       * Serial, for the same class of reason as `index-stream` below and one
       * specific number: elitea-main admits FOUR concurrent replay streams per
       * principal (`internal/api/v2/executions/events_admission.go`), and every
       * journey in this project signs in as the same chat persona. Each one
       * holds an execution stream for the length of a turn while the app also
       * holds its notifications stream, so two of them in parallel sit on the
       * edge of that budget. Measured: run together over three workers, the
       * second journey's `/executions/{id}/events` answered 429 and the failure
       * read as "the browser cannot read the stream" — a statement about the
       * harness, not the feature. Serially, they pass.
       *
       * WHERE THE SERIALISATION ACTUALLY COMES FROM: `--workers=1`, passed on
       * the `chat-stream` invocation in `scripts/chat-stream-e2e.sh`. That
       * script is the ONLY entry point — the continuous-integration jobs
       * (`chat-stream-rust` and `chat-stream-real` in .github/workflows/ci-web-e2e.yml)
       * run it, and so does every local run — so the pin lives there once and
       * covers all of them.
       *
       * `fullyParallel: false` does NOT do it, and it is important not to read
       * this line as if it did. It orders tests WITHIN a file. Every spec this
       * project matches holds exactly ONE test in a file of its own, so there
       * has never been anything for it to order, and `workers: 4` above still
       * started all three files at once — against the very budget this note is
       * about. It is kept because it costs nothing and becomes correct the
       * moment one of those files grows a second test.
       */
      fullyParallel: false,
    },

    /*
     * ── code-sandbox-stack — the agent `run_code` tool on the REAL code sandbox ─
     *
     * The full standalone stack plus the Docker code sandbox
     * (deploy/docker-compose.sandbox.yml: a supervisor on the runner's Docker
     * socket, TLS Postgres, digest-pinned runner images), brought up by
     * scripts/code-sandbox-e2e.sh and run by the `code-sandbox` job in
     * .github/workflows/ci-web-e2e.yml (#2206, #2208). The model is the mock
     * (a scripted `run_code` call); the sandbox is not: each journey asserts
     * the tool result the real runner returned.
     *
     * Serial, for the same four-streams-per-principal budget as `chat-stream`,
     * and through the same `--workers=1` pin in the script.
     */
    {
      name: 'code-sandbox-stack',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.chat,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: /streaming\/code-sandbox\..+\.spec\.ts/,
      fullyParallel: false,
    },

    /*
     * ── chat-stream-real — the structural chat journeys against a REAL model ─
     *
     * The same stack as `chat-stream` with the `real-llm` compose profile
     * (deploy/docker-compose.standalone-full.yml, service `llm-real`): a
     * digest-pinned llama.cpp image serving Qwen3-0.6B, seeded through the
     * self-hosted path and named to the specs by E2E_CHAT_MODEL. Run by the
     * `chat-stream-real` job in .github/workflows/ci-web-e2e.yml through
     * scripts/chat-stream-e2e.sh with PLAYWRIGHT_PROJECT=chat-stream-real.
     *
     * An EXPLICIT list, not a regex, because membership is a per-spec
     * judgement that a filename cannot express. A spec belongs here only when
     * every assertion it makes holds against text nobody scripted: no echo,
     * no `[[mock:…]]` marker, no sentinel, no journal read, no timing keyed
     * on MOCK_LLM_CHUNK_DELAY_MS. The audit that placed each one lives in
     * the `llm-real` service comment; the short version:
     *
     *   admin-providers   no model turn at all; the live check branches on
     *                     the captured verdict, so any upstream passes
     *   agent             answer asserted non-empty, stored row without
     *                     `contains`
     *   mcp               stored non-error answer; the refusal string it
     *                     matches is the runtime's, not the model's
     *   pipeline*         trace must name the LLM node(s); every one of them
     *                     already says "the graph runs a real model, which
     *                     echoes nothing"
     *   regenerate        the echo `contains` is relaxed under
     *                     E2E_CHAT_MODEL; the regeneration half polls
     *                     `execution_generation`, never text
     *
     * Deliberately NOT here, and not because they are mock-bound:
     *   nested-agent      its prompt ORDERS delegation; the mock never
     *                     takes the offer, a real model will, and the spec
     *                     fails on the child's `is_error` — real signal,
     *                     but a flake by construction at 0.6B
     *   agent-tools       arms seven internal tools for a 0.6B model to
     *                     mis-call; same shape of flake
     * Both are the first candidates once a larger model or a judgement on
     * tool-call quality exists. The nine echo/marker/journal specs (stop,
     * hitl, toolkit, toolkit-hitl, variables, attachments, streaming,
     * multiturn) stay on `chat-stream`; the mock is what makes them
     * assertable at all.
     *
     * Serial for the same execution-stream budget as `chat-stream`, and
     * through the same `--workers=1` pin in the script.
     */
    {
      name: 'chat-stream-real',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.chat,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: [
        /streaming\/chat\.admin-providers\.spec\.ts/,
        /streaming\/chat\.agent\.spec\.ts/,
        /streaming\/chat\.mcp\.spec\.ts/,
        /streaming\/chat\.pipeline\.spec\.ts/,
        /streaming\/chat\.pipeline-authored\.spec\.ts/,
        /streaming\/chat\.pipeline-multinode\.spec\.ts/,
        /streaming\/chat\.regenerate\.spec\.ts/,
      ],
      fullyParallel: false,
    },

    /*
     * ── chat-stream-real-nightly — the real-model lane's exploratory superset ─
     *
     * Everything in `chat-stream-real` plus the two specs it deliberately
     * leaves out, `nested-agent` and `agent-tools`: the ones whose prompts
     * OFFER a tool call that the mock never takes and a real model will. On a
     * pull request that is a flake by construction at 0.6B; on a schedule it
     * is the measurement that decides when they can join the PR lane. Run by
     * .github/workflows/nightly-real-llm.yml.
     */
    {
      name: 'chat-stream-real-nightly',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.chat,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: [
        /streaming\/chat\.admin-providers\.spec\.ts/,
        /streaming\/chat\.agent\.spec\.ts/,
        /streaming\/chat\.agent-tools\.spec\.ts/,
        /streaming\/chat\.mcp\.spec\.ts/,
        /streaming\/chat\.nested-agent\.spec\.ts/,
        /streaming\/chat\.pipeline\.spec\.ts/,
        /streaming\/chat\.pipeline-authored\.spec\.ts/,
        /streaming\/chat\.pipeline-multinode\.spec\.ts/,
        /streaming\/chat\.regenerate\.spec\.ts/,
      ],
      fullyParallel: false,
    },

    /*
     * ── toolkits-live — the legacy credential-bound toolkit cases ──────────
     *
     * See the LIVE LANES note above and `e2e/live/README.md`. Serial and on
     * the chat persona for the same two reasons `chat-stream` states: the
     * turns run through the same single-consumer execution plane, and the
     * personal project is where `/llm` resolves the provider credential from
     * (#290).
     */
    {
      name: 'toolkits-live',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.chat,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: /live\/toolkits\..+\.spec\.ts/,
      testIgnore: unconfiguredLiveToolkitSpecs(),
      fullyParallel: false,
      retries: 0,
    },

    /*
     * ── image-live — image creation against a real image-capable model ─────
     *
     * `deploy/mock-llm/server.py` serves chat completions and nothing else,
     * so these two cannot run on any other project. `E2E_LIVE_IMAGE_MODEL`
     * names the model row as the picker spells it; without it the project
     * lists nothing and a `--project=image-live` run fails on Playwright's
     * own "no tests found".
     */
    {
      name: 'image-live',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.chat,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: LIVE_IMAGE_SPECS,
      testIgnore: liveImageModel() === '' ? [LIVE_IMAGE_SPECS] : [],
      fullyParallel: false,
      retries: 0,
    },

    /*
     * ── index-stream (#93 Surface A) — the index definition-of-done journey ──
     *
     * Its own project for the same reason `chat-stream` is: it needs the FULL
     * standalone stack (runtime plane + agent worker), plus the `seed-index`
     * rows. `scripts/index-stream-e2e.sh` provisions both and points this
     * project at the result, so it never runs by accident against a stack that
     * would fail it for the wrong reason.
     *
     * Shares `STORAGE_STATE.chat`: that persona OWNS a personal project, and
     * the index permissions — including `models.applications.index_meta.details`,
     * which project 1 does NOT grant — are seeded there.
     *
     * Chromium only: this asserts a transport and a render, not a rasteriser.
     */
    {
      name: 'index-stream',
      use: {
        ...devices['Desktop Chrome'],
        storageState: STORAGE_STATE.chat,
        launchOptions: CHROMIUM_LAUNCH_OPTIONS,
      },
      dependencies: ['setup'],
      testMatch: /streaming\/index\..+\.spec\.ts/,
      /*
       * Serial, overriding the top-level `fullyParallel`. These two tests drive
       * the SAME toolkit through the SAME single-consumer execution plane, so
       * running them against each other measures the stack's concurrency, not
       * the feature. Measured on the standalone stack: with the suite spread
       * over three workers, elitea-main's pool saturated and
       * `list project configurations` timed out, which surfaced as the start
       * POST never being answered — a 40s `waitForResponse` timeout that reads
       * exactly like "the Index button does nothing". Serially, 3x3 green.
       */
      fullyParallel: false,
    },
  ],

  // Bring up the real E2E stack before the test run.
  webServer: {
    // `up` exits once all services are healthy; `seed` then applies the DB
    // schema and creates the OIDC personas + RBAC grants that auth.setup logs
    // in as. Running only `up` left every persona non-existent, so no clean run
    // could authenticate (PR #82 validation, blocker 5).
    command: `${__dirname}/scripts/e2e-stack.sh up && ${__dirname}/scripts/e2e-stack.sh seed`,
    url: BASE_URL + '/app/',
    /*
     * `E2E_REUSE_STACK=1` forces reuse regardless of CI (issue #61, item 3).
     *
     * The visual job cannot use the plain `!CI` rule. Baselines are only valid
     * when rendered inside the pinned `mcr.microsoft.com/playwright:v1.62.0-noble`
     * image — a bare `npx playwright test` on the runner's own OS rasterises
     * fonts differently and every snapshot diffs. But the stack itself needs a
     * container runtime, so it has to come up on the HOST and the test run goes
     * into the container with `--network host`. In that shape `CI` is set, so
     * `reuseExistingServer` would be false and Playwright would try to bring the
     * stack up a second time — from inside a container that has no podman/docker.
     *
     * A job container instead of `docker run --network host` does not work
     * either: GitHub job containers do not share the runner's network namespace,
     * so `BASE_URL=http://localhost:8082` would not reach a host-side stack.
     */
    reuseExistingServer: process.env['E2E_REUSE_STACK'] === '1' || !process.env['CI'],
    // Allow up to 3 minutes for image builds + postgres migrations on a cold start.
    timeout: 180_000,
  },

  outputDir: 'playwright-results',
  snapshotDir: 'e2e/snapshots',
});
