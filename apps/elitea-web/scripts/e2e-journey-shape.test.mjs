/**
 * The two shape rules the admin journeys regressed on (issues #539 and #544).
 *
 * ## Why a static test, and not a journey
 *
 * Both defects are properties of the SUITE, not of a screen: how many results
 * one failure destroys, and whether an assertion depends on the size of a
 * table. A journey cannot state either — it would have to fail 20 times on one
 * stack to reach the second, and it would have to fail on purpose to reach the
 * first. This file states them where they can be read in one second, and it
 * runs in the `scripts` vitest project on every CI run of ci-web.yml.
 *
 * ## The rules
 *
 *  1. `admin.features.spec.ts` is not serial AT FILE LEVEL. It was, and one
 *     failed test then made Playwright report the eight tests after it as "did
 *     not run" — neither a pass nor a failure. Three runs of `E2E (webkit)`
 *     reported the same eight. `serial` is kept for the three tests that really
 *     do run in an order, inside their own describe. Every OTHER journey is
 *     swept too: a file that runs serially has to be named in
 *     `FILE_LEVEL_SERIAL` and has to still be serial, so the shape stays a
 *     decision rather than something that spread. The newest entry —
 *     `support.widget.spec.ts`, whose four tests compete for one
 *     platform-wide flag and queued instead of running — must also SAY in the
 *     spec why it is exempt.
 *  2. `admin.app-requests.spec.ts` reads the moderation queue by NAME. It used
 *     to ask for `?limit=100&offset=0` and search the answer, and the queue
 *     sorts oldest-first — so its own newest row fell off the end once the
 *     table passed 100 rows, and the failure read as a lost request.
 *  3. No journey ENDS A SESSION it does not own. `auth.setup.ts` mints one
 *     server-side session per persona and all four workers replay its cookie;
 *     since shared migration 0117 a logout REVOKES that row, so one journey
 *     signing out on the shared state signs out the whole suite. Measured on
 *     the 1.60.0 smoke run: 21 chromium journeys failed downstream of J4,
 *     none for a reason of its own, and the refusal a revoked session
 *     produced — `401 missing authorization header` — read exactly like a
 *     route that was never wired. That reading is closed: the refusal now
 *     says `code: session_revoked` (#538), which `e2e/fixtures/api.ts`'s
 *     `describeRefusal` turns into this rule's name in the report.
 *
 * Each rule is checked twice: against the real file, and against the shape the
 * file had before the correction. A rule with no failing case is a rule that
 * can be satisfied by returning "clean" for everything — the whole reason
 * `check-gates-selftest.mjs` exists.
 */
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

import { LEGS, SMOKE_LEG } from '../../../scripts/ci/e2e-legs.mjs';

const APP = join(dirname(fileURLToPath(import.meta.url)), '..');

const read = (relative) => readFileSync(join(APP, relative), 'utf8');

/**
 * Every directory that holds journey SPECS.
 *
 * `e2e/live` joined the list when the credential-gated lanes landed: rule 3 is
 * about the shared session, and a live journey signs in on the same storage
 * state every other one does. A rule that enumerated only `e2e/journeys` would
 * have gone on reporting "clean" for a directory it never opened — the
 * "absence reads as correctness" shape this file exists to close.
 */
const JOURNEY_ROOTS = ['e2e/journeys', 'e2e/live'];
const REDIRECT_SPEC = 'e2e/journeys/shell/shell.redirect.spec.ts';
const FEATURES_SPEC = 'e2e/journeys/admin/admin.features.spec.ts';
const APP_REQUESTS_SPEC = 'e2e/journeys/admin/admin.app-requests.spec.ts';
const SEED_SCRIPT = 'scripts/e2e-stack.sh';
const WIDGET_SPEC = 'e2e/journeys/support/support.widget.spec.ts';
const ENTRYPOINTS_SPEC = 'e2e/journeys/support/support.entrypoints.spec.ts';
const CONTEXT_BUDGET_SPEC = 'e2e/journeys/chat/chat.contextBudget.spec.ts';

/**
 * Every journey that runs its WHOLE file in one worker, in order.
 *
 * Rule 1 forbids that shape by default, because one failure then reports each
 * test after it as "did not run" — neither a pass nor a failure. The list is
 * an allowlist, not a description: a file that turns itself serial without
 * being named here fails this gate, so the shape stays a decision somebody
 * made rather than one that spread.
 *
 * The five without a `mustSay` predate the rule and carry their reason in
 * their own headers (an ordered generation, an ordered admin form). The sixth
 * is the waiver this gate exists to hold open, and it has to SAY why in the
 * spec, where the next reader of that file meets it: `support.widget.spec.ts`'s
 * four tests all take the same platform-wide flag
 * (`support_assistant_enabled`), and `fullyParallel` puts them on four workers
 * that then queue for it — measured, three `afterAll` hooks over their 120 s
 * budget and one test dead inside `page.goto` after 210 s. One worker has no
 * queue.
 *
 * The seventh is the same shape one layer down. `chat.contextBudget.spec.ts`'s
 * two tests both write `default_context_management`, which hangs off the
 * PERSONA and not off anything either test created, and the second one opens
 * by writing back the very value the first one has just replaced. On two
 * workers that is a suite writing over its own assertion, and it reported
 * itself as a product defect ("a changed profile budget must reach the
 * panel") in both engines. It has to SAY that, because the next reader's
 * first instinct — the one the previous fix took — is a browser cache.
 */
const FILE_LEVEL_SERIAL = [
  { path: 'e2e/journeys/deepwiki/deepwiki.real-engine.spec.ts' },
  { path: 'e2e/journeys/deepwiki/deepwiki.generation.spec.ts' },
  { path: 'e2e/journeys/admin/admin.schedules.spec.ts' },
  { path: 'e2e/journeys/admin/admin.configuration.spec.ts' },
  { path: APP_REQUESTS_SPEC },
  { path: WIDGET_SPEC, mustSay: /ONE WORKER, IN ORDER/ },
  { path: ENTRYPOINTS_SPEC, mustSay: /ONE PLATFORM FLAG, IN ORDER/ },
  { path: CONTEXT_BUDGET_SPEC, mustSay: /ONE ACCOUNT, ONE WRITER/ },
];

/* ── rule 1 ─────────────────────────────────────────────────────────────── */

/**
 * The 1-based lines that put a whole FILE into serial mode.
 *
 * Column zero is the discriminator, and it is enough: a `describe.configure`
 * inside a describe block is indented by the block it configures, and that one
 * is wanted. `test.describe.configure` outside any block configures the file.
 */
export function fileLevelSerialLines(source) {
  return source
    .split('\n')
    .map((line, index) => ({ line, number: index + 1 }))
    .filter(
      (entry) =>
        /^\w+\.describe\.configure\(\{\s*mode:\s*['"]serial['"]/.test(entry.line) ||
        /^\w+\.describe\.serial\b/.test(entry.line),
    )
    .map((entry) => entry.number);
}

/** The 1-based lines that put one describe BLOCK into serial mode. */
export function scopedSerialLines(source) {
  return source
    .split('\n')
    .map((line, index) => ({ line, number: index + 1 }))
    .filter((entry) => /^\s+\w+\.describe\.configure\(\{\s*mode:\s*['"]serial['"]/.test(entry.line))
    .map((entry) => entry.number);
}

/* ── rule 2 ─────────────────────────────────────────────────────────────── */

/**
 * Reads of a list endpoint that page instead of naming what they want.
 *
 * A line that sends `limit=` and no filter asks for "the first page of
 * everything" and then hopes the row is on it. The moderation queue offers an
 * exact `entity_id` filter, so the hope is not needed.
 *
 * A paged read that genuinely cannot filter — the route offers nothing
 * narrower, or the assertion NEEDS the exhaustive listing (the clerical
 * pin's before/after sweep) — satisfies this rule by carrying its
 * justification on the SAME line, naming `entity_id` in it: the reviewer
 * sees the reason where the read happens, and a bare hopeful page still
 * fails.
 */
export function unfilteredPagedReads(source) {
  return source
    .split('\n')
    .map((line) => line.trim())
    // A comment that QUOTES the old URL is how the correction explains itself,
    // so a rule that reads comments as code can only be satisfied by deleting
    // the account of what went wrong.
    .filter((line) => !line.startsWith('*') && !line.startsWith('//') && !line.startsWith('/*'))
    .filter((line) => line.includes('?limit=') && !line.includes('entity_id'));
}

/**
 * The body of the file-level `afterAll` hook, or `''` when there is none.
 *
 * Read as text, and only as far as the first line that closes at column zero:
 * a rule that searched the WHOLE file would be satisfied by a delete made
 * anywhere in it, including by the one J34g makes inside a test.
 */
export function teardownBody(source) {
  const start = source.indexOf('adminTest.afterAll(');
  if (start < 0) return '';
  const rest = source.slice(start);
  const end = rest.indexOf('\n});');
  return end < 0 ? rest : rest.slice(0, end);
}

/* ── rule 3 ─────────────────────────────────────────────────────────────── */

/**
 * The `test(...)` blocks that end a session while running on the SHARED
 * persona state.
 *
 * A test ends a session when its body reaches `/auth/logout` or clicks
 * the "Log out" control, or when it completes a limited (`max_age`) sign-in
 * at the identity provider: such a sign-in from a signed-in browser rotates
 * that browser's session cookie (#2597). It OWNS the session when it takes the `browser`
 * fixture and makes its own context, which is what `e2e/fixtures/session.ts`
 * exists for. A test that takes `page` is running on the file the setup
 * project wrote, and every other worker holds the same cookie.
 *
 * Read as source rather than run as a journey for the same reason rules 1 and
 * 2 are: this is a property of the SUITE. The failure it prevents does not
 * appear in the offending test at all — that one passes — it appears in
 * whatever ran after it, as an authentication error with no cause nearby.
 */
export function sessionEndingTestsOnSharedState(source) {
  const offenders = [];
  // Split on the start of each `test(` / `adminTest(` block at column zero.
  const blocks = source.split(/\n(?=\w*[Tt]est\()/);
  for (const block of blocks) {
    const opening = /^\w*[Tt]est\(\s*(['"`])(.*?)\1\s*,\s*async\s*\(\{([^}]*)\}/s.exec(block);
    if (opening === null) continue;
    const [, , title, fixtures] = opening;
    const body = block
      .split('\n')
      .map((line) => line.trim())
      // A comment that QUOTES the endpoint is how the correction explains
      // itself; a rule that read comments as code could only be satisfied by
      // deleting the account of what went wrong.
      .filter((line) => !line.startsWith('*') && !line.startsWith('//') && !line.startsWith('/*'))
      .join('\n');
    // A LIMITED sign-in ends one too: since #2597 a `max_age` sign-in from a
    // signed-in browser upgrades THAT session and rotates its cookie, so the
    // identifier every other worker replays is unknown from then on
    // (`session_unknown`, issue 2547's journey on 30cca8963). A plain sign-in
    // (J3's popup) mints a new session and leaves the shared one alone.
    const endsASession =
      body.includes('/auth/logout') ||
      /name:\s*'Log out'/.test(body) ||
      (/name:\s*'Authorize'/.test(body) && body.includes('max_age'));
    if (!endsASession) continue;
    const ownsItsSession = fixtures.includes('browser') && body.includes('browser.newContext(');
    if (!ownsItsSession) offenders.push(title);
  }
  return offenders;
}

/** Every journey spec under `e2e/journeys`, as `[relative path, source]`. */
function journeySpecs() {
  const found = [];
  const walk = (relative) => {
    for (const entry of readdirSync(join(APP, relative), { withFileTypes: true })) {
      const child = `${relative}/${entry.name}`;
      if (entry.isDirectory()) walk(child);
      else if (entry.name.endsWith('.spec.ts')) found.push([child, read(child)]);
    }
  };
  for (const root of JOURNEY_ROOTS) walk(root);
  return found;
}

/* ── the rules, on the real files and on the shape they replaced ────────── */

describe('#539 — one failure must not hide eight journeys', () => {
  it('admin.features.spec.ts is not serial at file level', () => {
    expect(fileLevelSerialLines(read(FEATURES_SPEC))).toEqual([]);
  });

  it('keeps serial for the ordered Help Center trio, in its own describe', () => {
    const source = read(FEATURES_SPEC);
    // Exactly one scoped group, and it holds three tests. A group that grows
    // is a group that hides results again.
    expect(scopedSerialLines(source)).toHaveLength(1);
    const group = source.slice(source.indexOf("adminTest.describe('the Help Center round trip'"));
    const closed = group.slice(0, group.indexOf('\n});'));
    expect(closed.match(/^ {2}adminTest\(/gm) ?? []).toHaveLength(3);
  });

  it('rejects the file-level shape the spec used to have', () => {
    const before = [
      "adminTest.use({ storageState: STORAGE_STATE.admin });",
      '',
      "adminTest.describe.configure({ mode: 'serial' });",
    ].join('\n');
    expect(fileLevelSerialLines(before)).toEqual([3]);
  });

  it('no journey runs its whole file serially without being named here', () => {
    const allowed = new Set(FILE_LEVEL_SERIAL.map((entry) => entry.path));
    const offenders = journeySpecs()
      .filter(([path, source]) => fileLevelSerialLines(source).length > 0 && !allowed.has(path))
      .map(([path]) => path);
    expect(offenders).toEqual([]);
  });

  it('every entry on that list is really serial, and the waiver says why', () => {
    for (const { path, mustSay } of FILE_LEVEL_SERIAL) {
      const source = read(path);
      // A listed file that is no longer serial is a stale exemption, and the
      // next file to take that name would inherit it in silence.
      expect(fileLevelSerialLines(source), `${path} is listed as serial but is not`).toHaveLength(1);
      if (mustSay === undefined) continue;
      // …and the reason is IN the spec, where its next reader meets it.
      expect(source, `${path} must state why it runs in one worker`).toMatch(mustSay);
    }
  });

  it('does not mistake a scoped group for a file-level one', () => {
    const scoped = ["adminTest.describe('group', () => {", "  adminTest.describe.configure({ mode: 'serial' });", '});'].join(
      '\n',
    );
    expect(fileLevelSerialLines(scoped)).toEqual([]);
    expect(scopedSerialLines(scoped)).toEqual([2]);
  });
});

describe('#544 — the app-requests journey must not read only the first page', () => {
  it('admin.app-requests.spec.ts names the row it reads', () => {
    expect(unfilteredPagedReads(read(APP_REQUESTS_SPEC))).toEqual([]);
  });

  it('rejects the unfiltered read the journey used to make', () => {
    const before =
      '      const response = await fetch(`${url}?limit=100&offset=0`, { credentials: ' +
      "'include' });";
    expect(unfilteredPagedReads(before)).toHaveLength(1);
  });

  it('reads a comment as prose, not as a read', () => {
    expect(unfilteredPagedReads(' * It used to ask for `?limit=100&offset=0` and search.')).toEqual(
      [],
    );
  });

  it('files every request through the helper that records it for the teardown', () => {
    const source = read(APP_REQUESTS_SPEC);
    expect(source).toContain('adminTest.afterAll(');
    // The record carries the AUTHOR as well as the name: the withdraw is scoped
    // to the session that filed the row, so a bare list of names cannot remove
    // the one the member persona filed.
    expect(source).toContain('filedEntities.push({ entity, author:');
  });

  /*
   * The teardown must DELETE, and prove it.
   *
   * The hook used to approve the rows it found still pending, because no delete
   * route existed. It does now, and a teardown that only decides leaves every
   * row behind — which is the half of #544 that stayed open after #610.
   */
  it('the teardown withdraws each row and re-reads it', () => {
    const source = read(APP_REQUESTS_SPEC);
    const hook = teardownBody(source);
    expect(hook).not.toEqual('');
    expect(hook).toContain('.delete(withdrawURL(');
    // The proof is the read-back through the operator's queue, not the delete's
    // own status code: a delete that reached the wrong row answers 200 too.
    expect(hook).toContain('queueByEntity(');
  });

  it('rejects a teardown that only decides the rows it filed', () => {
    const before = [
      'adminTest.afterAll(async () => {',
      "  const decided = await api.put(DECISION_URL, { data: { id: row.id, status: 'approved' } });",
      '});',
    ].join('\n');
    const hook = teardownBody(before);
    expect(hook).not.toEqual('');
    expect(hook).not.toContain('.delete(withdrawURL(');
  });

  it('the seed removes the probe rows earlier runs left behind', () => {
    const seed = read(SEED_SCRIPT);
    expect(seed).toContain('DELETE FROM centry.moderation_state');
    // …and keeps the two rows journeys 34 and 34c assert against.
    expect(seed).toContain("NOT IN ('e2e_app_request_probe_chromium', 'e2e_app_request_probe_webkit')");
  });
});

describe('#830 — a logout must not sign out every other worker', () => {
  it('no journey ends a session it did not create', () => {
    const offenders = journeySpecs().flatMap(([path, source]) =>
      sessionEndingTestsOnSharedState(source).map((title) => `${path} › ${title}`),
    );
    expect(offenders).toEqual([]);
  });

  it('J4 signs in through the provider before it signs out', () => {
    const source = read(REDIRECT_SPEC);
    expect(source).toContain("signInThroughOidc(page, 'e2e-member@autotest.local'");
    expect(source).toContain("browser.newContext({ storageState: undefined })");
  });

  it('rejects the shape J4 had, which took the shared page fixture', () => {
    const before = [
      "test('J4: logout clears user state and el.* storage', async ({ page }) => {",
      "  await page.goto(BASE_URL + '/app/settings/profile');",
      "  const logoutItem = page.getByRole('button', { name: 'Log out', exact: true });",
      '  await logoutItem.click();',
      '});',
    ].join('\n');
    expect(sessionEndingTestsOnSharedState(before)).toEqual([
      'J4: logout clears user state and el.* storage',
    ]);
  });

  it('accepts a test that makes its own context', () => {
    const after = [
      "test('J4: logout clears user state and el.* storage', async ({ browser }) => {",
      '  const context = await browser.newContext({ storageState: undefined });',
      '  const page = await context.newPage();',
      "  const logoutItem = page.getByRole('button', { name: 'Log out', exact: true });",
      '  await logoutItem.click();',
      '});',
    ].join('\n');
    expect(sessionEndingTestsOnSharedState(after)).toEqual([]);
  });

  it('rejects a limited sign-in on the shared state, which rotates its cookie (#2597)', () => {
    const limited = [
      "test('a critical action asks for a recent sign-in', async ({ page }) => {",
      "  expect(new URL(page.url()).searchParams.get('max_age')).toBe('900');",
      "  await page.getByRole('button', { name: 'Authorize', exact: true }).click();",
      '});',
    ].join('\n');
    expect(sessionEndingTestsOnSharedState(limited)).toEqual(['a critical action asks for a recent sign-in']);
    const plain = limited.replace(/^.*max_age.*$/m, '');
    expect(sessionEndingTestsOnSharedState(plain)).toEqual([]);
  });
});

/* ── rule 4 ─────────────────────────────────────────────────────────────── */

/**
 * Does this `playwright.config.ts` let the persona sign-ins run together?
 *
 * Reads the `setup` project's OWN block — from its `name: 'setup'` line to the
 * line that closes it at the same indent — because `fullyParallel` appears on
 * three other projects in the same file and a whole-file search would be
 * satisfied by any of them.
 */
export function setupProjectRunsInParallel(source) {
  const lines = source.split('\n');
  const start = lines.findIndex((line) => /name:\s*'setup'/.test(line));
  if (start === -1) return true;
  const indent = (lines[start].match(/^\s*/) ?? [''])[0].length;
  const body = [];
  for (let index = start; index < lines.length; index += 1) {
    body.push(lines[index]);
    if (index > start && /^\s*\},?\s*$/.test(lines[index]) && (lines[index].match(/^\s*/) ?? [''])[0].length < indent) {
      break;
    }
  }
  return !/fullyParallel:\s*false/.test(body.join('\n'));
}

/**
 * Answers `readPersonalProjectId` accepts as "this persona owns a personal
 * project", ignoring prose.
 *
 * The rule is about ONE of them: the seeded project id. `resolvePersonalProjectID`
 * answers it for any caller that holds a role on project 1 and owns nothing of
 * its own, so a poll that stops at the first non-empty answer stops instantly
 * and proves nothing.
 */
export function personalProjectPollAcceptsSeededId(source) {
  const body = source.slice(source.indexOf('async function readPersonalProjectId'));
  if (body === '') return true;
  const code = body
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => !line.startsWith('*') && !line.startsWith('//') && !line.startsWith('/*'))
    .join('\n');
  return !code.includes('DEFAULT_PROJECT_ID');
}

describe('#839 — every persona must leave the setup owning a personal project', () => {
  /*
   * Sign-in only ASKS for the personal project. The provisioner runs one
   * attempt at a time and DROPS the rest, and `GET /social/author` hides the
   * absence behind the seeded project 1, which also stops it re-arming the
   * provisioner. So the persona that lost the race owns nothing for the whole
   * run — and the suite still passes, in the other of two self-consistent
   * worlds. Six visual baselines flipped between those worlds from run to run
   * with identical pixel counts each time.
   */
  it('the three sign-ins do not compete for the single provisioning slot', () => {
    expect(setupProjectRunsInParallel(read('playwright.config.ts'))).toBe(false);
  });

  it('rejects the setup project shape that let them run together', () => {
    const before = [
      '  projects: [',
      '    {',
      "      name: 'setup',",
      '      testMatch: /auth\\.setup\\.ts/,',
      '      use: { ...devices },',
      '    },',
      '    {',
      "      name: 'chromium',",
      '      fullyParallel: false,',
      '    },',
      '  ],',
    ].join('\n');
    expect(setupProjectRunsInParallel(before)).toBe(true);
  });

  it('the personal-project wait rejects the seeded project as an answer', () => {
    expect(personalProjectPollAcceptsSeededId(read('e2e/auth.setup.ts'))).toBe(false);
  });

  it('rejects the poll that stopped at the first non-empty answer', () => {
    const before = [
      'async function readPersonalProjectId(page) {',
      '  let id;',
      '  await expect',
      '    .poll(async () => {',
      "      const author = await page.request.get(BASE_URL + '/api/v2/social/author/');",
      "      if (!author.ok()) return '';",
      "      id = (await author.json()).personal_project_id;",
      "      return id ?? '';",
      '    })',
      "    .not.toBe('');",
      '  return id;',
      '}',
    ].join('\n');
    expect(personalProjectPollAcceptsSeededId(before)).toBe(true);
  });

  it('reads a comment naming the seeded id as prose, not as a check', () => {
    const commentOnly = [
      'async function readPersonalProjectId(page) {',
      '  // DEFAULT_PROJECT_ID is what the fallback answers.',
      "  return '';",
      '}',
    ].join('\n');
    expect(personalProjectPollAcceptsSeededId(commentOnly)).toBe(true);
  });
});

/* ── rule 5 ─────────────────────────────────────────────────────────────── */

/**
 * The live lanes' contract, stated where it can be read in one second.
 *
 * `e2e/live` holds the journeys ported from the legacy suite's
 * credential-bound cases. The wave rule they exist for is that a legacy test
 * is REUSED wherever its prerequisites exist and never parked behind a
 * permanent skip — and a skip is exactly what a tired author reaches for when
 * a credential is missing. Two properties keep that honest, and neither is
 * visible from inside any one spec:
 *
 *  1. NO `test.skip` under `e2e/live`. A skipped test is reported as a
 *     pass-shaped row; an unconfigured provider must contribute zero rows.
 *  2. The config GATES the lanes on the environment. Without the gate every
 *     live spec would list on every run and fail for want of a secret, which
 *     reads as a broken suite rather than as an unconfigured machine.
 */
export function liveSkips(specs) {
  return specs
    .filter(([path]) => path.startsWith('e2e/live/'))
    .flatMap(([path, source]) =>
      source
        .split('\n')
        .map((line, index) => ({ line: line.trim(), number: index + 1 }))
        // A comment that explains the rule is prose, not a skip.
        .filter((entry) => !entry.line.startsWith('*') && !entry.line.startsWith('//'))
        .filter((entry) => /\btest\.skip\s*\(/.test(entry.line) || /\btest\.fixme\s*\(/.test(entry.line))
        .map((entry) => `${path}:${entry.number}`),
    );
}

/** Does the config compute a live project's `testIgnore` from the environment? */
export function liveProjectsAreEnvironmentGated(source) {
  return (
    source.includes('testIgnore: unconfiguredLiveToolkitSpecs()') &&
    source.includes("testIgnore: liveImageModel() === '' ? [LIVE_IMAGE_SPECS] : []")
  );
}

describe('the live lanes must never claim coverage they did not take', () => {
  it('no journey under e2e/live skips itself', () => {
    expect(liveSkips(journeySpecs())).toEqual([]);
  });

  it('rejects the shape a missing credential invites', () => {
    const before = [
      "test('LIVE-TK-github-1: …', async ({ page }) => {",
      "  test.skip(!process.env.E2E_LIVE_GITHUB_TOKEN, 'no GitHub token');",
      '});',
    ].join('\n');
    expect(liveSkips([['e2e/live/toolkits.github.spec.ts', before]])).toEqual([
      'e2e/live/toolkits.github.spec.ts:2',
    ]);
  });

  it('reads a comment about skipping as prose', () => {
    const commentOnly = ['// There is no test.skip( here, and there must never be one.'].join('\n');
    expect(liveSkips([['e2e/live/README.spec.ts', commentOnly]])).toEqual([]);
  });

  it('both live projects take their testIgnore from the environment', () => {
    expect(liveProjectsAreEnvironmentGated(read('playwright.config.ts'))).toBe(true);
  });

  it('rejects a live project that lists its specs unconditionally', () => {
    const before = [
      "      name: 'toolkits-live',",
      '      testMatch: /live\\/toolkits\\..+\\.spec\\.ts/,',
      '      fullyParallel: false,',
    ].join('\n');
    expect(liveProjectsAreEnvironmentGated(before)).toBe(false);
  });
});

/* ── rule 6 ─────────────────────────────────────────────────────────────── */

/**
 * The destructive fixture self-test must run where it can neither meet a
 * running journey NOR take one down with it.
 *
 * API-FX3 calls `sweepAutotestEntities`, which deletes every `autotest_`
 * conversation, agent and pipeline in the shared project. Two properties are
 * needed, and the first attempt bought one by giving up the other:
 *
 *  1. IT MUST NOT RUN BESIDE THE JOURNEYS IT WOULD SWEEP. Run in `chromium`
 *     or `webkit` it would delete, at an unpredictable moment, whatever
 *     twenty other journeys were holding, and every one of them would fail on
 *     a 404 for a row it created — with no cause anywhere near the failure.
 *  2. ITS OWN FAILURE MUST NOT SKIP ANYTHING. It first ran in an ordering
 *     project that both engines DEPENDED on. A dependency's failure skips its
 *     dependents, so one failing assertion here reported `308 did not run`
 *     and the whole browser suite went unmeasured (measured on b705c058).
 *
 * `teardown` gives both. Playwright runs a teardown project after its parent
 * and after everything that depends on the parent, so the sweep meets a
 * finished run rather than a starting one — and nothing depends on IT, so it
 * reports its own failure and skips nobody.
 *
 * The rule therefore checks four things: the file is named, it owns a
 * project, `setup` declares that project as its teardown, and NO project
 * lists it as a dependency.
 */
export function sweepJourneyIsIsolated(source) {
  const named = source.includes(
    'const FIXTURE_ISOLATION_JOURNEY = /journeys\\/api\\/api\\.fixture-isolation\\.spec\\.ts/',
  );
  const owned = source.includes("name: 'fixtures-sweep'");
  const isTeardown = /teardown:\s*'fixtures-sweep'/.test(source);
  // A dependency edge is exactly what makes a failure here skip a suite.
  const dependedOn = /dependencies:\s*\[[^\]]*'fixtures-sweep'/.test(source);
  // Once per engine project: neither may pick the file up itself.
  const ignored = (source.match(/^\s*FIXTURE_ISOLATION_JOURNEY,$/gm) ?? []).length;
  return named && owned && isTeardown && !dependedOn && ignored === 2;
}

describe('the sweep must not run beside the journeys it would sweep', () => {
  it('the fixture self-tests own a teardown project and are ignored by both engines', () => {
    expect(sweepJourneyIsIsolated(read('playwright.config.ts'))).toBe(true);
  });

  it('rejects a config that let one engine pick the sweep up', () => {
    const before = [
      "const FIXTURE_ISOLATION_JOURNEY = /journeys\\/api\\/api\\.fixture-isolation\\.spec\\.ts/;",
      "      teardown: 'fixtures-sweep',",
      "      name: 'fixtures-sweep',",
      '        FIXTURE_ISOLATION_JOURNEY,',
    ].join('\n');
    expect(sweepJourneyIsIsolated(before)).toBe(false);
  });

  /*
   * The shape that actually failed. Every other property held — the file was
   * named, it owned a project, both engines ignored it — and the dependency
   * edge alone turned one red assertion into an unmeasured suite.
   */
  it('rejects the dependency edge that made one failure skip 308 journeys', () => {
    const before = [
      "const FIXTURE_ISOLATION_JOURNEY = /journeys\\/api\\/api\\.fixture-isolation\\.spec\\.ts/;",
      "      name: 'fixtures-sweep',",
      "      dependencies: ['setup', 'toolkits-empty', 'fixtures-sweep'],",
      '        FIXTURE_ISOLATION_JOURNEY,',
      '        FIXTURE_ISOLATION_JOURNEY,',
    ].join('\n');
    expect(sweepJourneyIsIsolated(before)).toBe(false);
  });

  it('accepts the teardown shape', () => {
    const after = [
      "const FIXTURE_ISOLATION_JOURNEY = /journeys\\/api\\/api\\.fixture-isolation\\.spec\\.ts/;",
      "      name: 'setup',",
      "      teardown: 'fixtures-sweep',",
      "      name: 'fixtures-sweep',",
      "      dependencies: ['setup', 'toolkits-empty'],",
      '        FIXTURE_ISOLATION_JOURNEY,',
      '        FIXTURE_ISOLATION_JOURNEY,',
    ].join('\n');
    expect(sweepJourneyIsIsolated(after)).toBe(true);
  });
});

/* ── rule 7 ─────────────────────────────────────────────────────────────── */

/**
 * The publish journeys' tenancy has to be SEEDED where the fixtures look for
 * it, and the two files have to agree on the names.
 *
 * `e2e/fixtures/api.ts` resolves the author project and the non-shared model
 * BY NAME — deliberately, so no journey repeats an id the seed picks out of a
 * reserved range. That makes the name a contract between two files that are
 * edited for different reasons and never run together: rename the project in
 * the seed and every publish journey fails at run time on CI with "the caller
 * is a member of no project of that name", which reads like a broken stack
 * rather than a rename.
 *
 * Three properties, and the third is the one that only fails on a FIRST seed:
 *
 *  1. the seed creates a project of the name the fixture asks for, and grants
 *     BOTH personas a membership in it — the API journeys run on the admin
 *     state while the project is member-owned, so one membership is not enough;
 *  2. the seed creates the model the fixture asks for, `shared = false`, which
 *     is what makes the private-model refusals refuse for their own reason;
 *  3. the model row is written AFTER the `DO $schemas$` loop that creates
 *     `p_<id>`. Written with the project rows it would fail on a missing
 *     relation the first time the seed ever runs, and pass on every re-run —
 *     the shape the schema loop's own comment records.
 */
export function publishTenancySeeded(seedSource, fixtureSource) {
  const projectName = /PUBLISH_AUTHOR_PROJECT_NAME = '([^']+)'/.exec(fixtureSource)?.[1] ?? '';
  const modelName = /PRIVATE_MODEL_NAME = '([^']+)'/.exec(fixtureSource)?.[1] ?? '';
  if (projectName === '' || modelName === '') return false;

  const projectInsert = seedSource.indexOf(`'${projectName}'`);
  if (projectInsert < 0) return false;

  // The loop is found by its BODY, not by the `DO $schemas$` label: the
  // label is quoted in a comment near the top of the seed, and an index that
  // stopped there would put the whole file "after the loop".
  const schemaLoop = seedSource.indexOf('PERFORM create_tenant_schema(');
  if (schemaLoop < 0 || schemaLoop < projectInsert) return false;
  const projectBlock = seedSource.slice(projectInsert, schemaLoop);
  const grantsBothPersonas =
    projectBlock.includes('e2e-member@autotest.local') &&
    projectBlock.includes('e2e-admin@autotest.local');

  const modelInsert = seedSource.indexOf(`'${modelName}'`);
  const modelIsPrivate = /shared = false|, false,/.test(
    seedSource.slice(modelInsert, modelInsert + 600),
  );
  return grantsBothPersonas && modelInsert > schemaLoop && modelIsPrivate;
}

describe('the publish journeys must find the tenancy their fixtures resolve', () => {
  it('the seed provisions the author project and the non-shared model', () => {
    expect(publishTenancySeeded(read(SEED_SCRIPT), read('e2e/fixtures/api.ts'))).toBe(true);
  });

  it('rejects a seed that renamed the project the fixtures ask for', () => {
    const seed = read(SEED_SCRIPT).replaceAll("'e2e-publish-author'", "'e2e-publishing'");
    expect(publishTenancySeeded(seed, read('e2e/fixtures/api.ts'))).toBe(false);
  });

  it('rejects a seed that grants only the owning persona a membership', () => {
    const seed = read(SEED_SCRIPT).replace(
      "WHERE u.email IN ('e2e-member@autotest.local', 'e2e-admin@autotest.local')\nON CONFLICT (project_id, user_id, role_id) DO NOTHING;\n\n-- The empty vault pair",
      "WHERE u.email = 'e2e-member@autotest.local'\nON CONFLICT (project_id, user_id, role_id) DO NOTHING;\n\n-- The empty vault pair",
    );
    expect(publishTenancySeeded(seed, read('e2e/fixtures/api.ts'))).toBe(false);
  });

  it('rejects the model row written before the schema loop that creates its schema', () => {
    const seed = read(SEED_SCRIPT);
    const row = "'e2e-private-model-llm', 'E2E-PRIVATE-MODEL'";
    const moved = seed
      .replace(row, 'ROW MOVED')
      .replace('PERFORM create_tenant_schema(', `${row}\nPERFORM create_tenant_schema(`);
    expect(publishTenancySeeded(moved, read('e2e/fixtures/api.ts'))).toBe(false);
  });
});

/* ── rule 8 ─────────────────────────────────────────────────────────────── */

/**
 * The seeded project's `secrets_header_value` is made by the STACK, and the
 * setup only asserts it.
 *
 * ## What the value is
 *
 * `secrets_header_value` is the `X-SECRET` the expanded version-details read
 * compares against — the call the SDK worker materializes a nested agent with,
 * and the one three API journeys authenticate with. A project without one
 * refuses every caller with 403 `This project has no secrets_header_value
 * secret`. It lives in the project's Fernet vault, so only elitea-main can
 * write it: `BackfillProjectSecretsHeaderValues` gives one to every row of
 * `centry.project` before the listeners bind. On this stack that pass ran at
 * `up`, against a database with no `centry` schema at all, so it saw nothing —
 * which is why the seed has to restart elitea-main after writing its rows.
 *
 * ## Why it is a rule and not a comment
 *
 * `auth.setup.ts` used to mint the value through the API, best-effort, with
 * the failure swallowed to a `console.warn`. That put a WRITE on the critical
 * path of a SCREENSHOT: the single row of the `settings-secrets` visual
 * baseline IS this secret, so a mint that failed for a reason of its own — a
 * persona without `configuration.secrets.secret.create`, a route absent from
 * the image under test — left the page drawing "No secrets" and the run
 * reported a visual diff on the Secrets page. The line that named the cause
 * sat in the setup log, which nobody reads when a picture has changed.
 *
 * Three properties, and each one alone restores that reading:
 *
 *  1. the seed restarts elitea-main AFTER it has written the project vaults —
 *     a restart before them repeats the pass that saw nothing;
 *  2. it PROVES the pass wrote one, by watching project 1's vault blob change,
 *     rather than only waiting for the container to report healthy: the pass
 *     logs a warning and returns success for a project it skipped;
 *  3. `auth.setup.ts` READS and asserts, and does not mint or swallow. A setup
 *     that repairs the absence cannot detect it, and the next reader of an
 *     empty Secrets page is a baseline diff again.
 */
export function runtimeSecretHeaderSeeded(seedSource, setupSource) {
  const vaultInsert = seedSource.indexOf('INSERT INTO centry.secrets_data');
  // The restart goes through lib/stack-backend.sh, which restarts the compose
  // service or the native process (E2E_STACK); either way it is this call.
  const restart = seedSource.indexOf('stack_restart elitea-main');
  if (vaultInsert < 0 || restart < 0 || restart < vaultInsert) return false;

  // The digest of project 1's vault, and a bounded wait on it AFTER the
  // restart. The reader is a function defined above the restart, so the wait is
  // what has to sit below it — a seed that reads the digest once and never
  // again proves the container came back, not that the pass wrote anything.
  const readsTheDigest = seedSource.includes(
    "md5(data) FROM centry.secrets_data WHERE id = 'project-${DEFAULT_PROJECT}'",
  );
  const waitsForIt = seedSource.slice(restart).includes('project_one_vault_digest');
  if (!readsTheDigest || !waitsForIt) return false;

  // The IMPORT and the CALL, not the prose: the doc comment on the assertion
  // names `resolveProjectSecretHeader` on purpose — it says where the mint went
  // — and a rule that read prose would forbid the sentence that explains it.
  if (/import\s*\{[^}]*resolveProjectSecretHeader[^}]*\}/.test(setupSource)) return false;
  const helperAt = setupSource.indexOf('async function assertRuntimeSecretHeader');
  if (helperAt < 0) return false;
  const helper = setupSource.slice(helperAt);
  if (helper.includes('console.warn') || helper.includes('resolveProjectSecretHeader(')) {
    return false;
  }
  return helper.includes('readProjectSecretHeader') && helper.includes('expect(');
}

describe("the seeded project's X-SECRET value is a property of the stack", () => {
  const SETUP = 'e2e/auth.setup.ts';

  it('the seed mints it and the setup asserts it', () => {
    expect(runtimeSecretHeaderSeeded(read(SEED_SCRIPT), read(SETUP))).toBe(true);
  });

  it('rejects a seed that never restarts elitea-main', () => {
    const seed = read(SEED_SCRIPT).replace(
      'stack_restart elitea-main',
      '# restart removed',
    );
    expect(runtimeSecretHeaderSeeded(seed, read(SETUP))).toBe(false);
  });

  it('rejects a restart that runs before the vaults it is meant to fill', () => {
    const seed = read(SEED_SCRIPT).replace(
      'stack_restart elitea-main',
      '# moved',
    );
    const moved = seed.replace(
      'INSERT INTO centry.secrets_data',
      'stack_restart elitea-main\nINSERT INTO centry.secrets_data',
    );
    expect(runtimeSecretHeaderSeeded(moved, read(SETUP))).toBe(false);
  });

  it('rejects a restart that waits for health instead of for the write', () => {
    const seed = read(SEED_SCRIPT).replaceAll('md5(data)', 'length(data)');
    expect(runtimeSecretHeaderSeeded(seed, read(SETUP))).toBe(false);
  });

  it('rejects a seed that reads the digest once and never waits on it', () => {
    const seed = read(SEED_SCRIPT);
    const poll = seed.indexOf('stack_restart elitea-main');
    const trimmed =
      seed.slice(0, poll) +
      seed.slice(poll).replaceAll('project_one_vault_digest', 'true # digest wait removed');
    expect(runtimeSecretHeaderSeeded(trimmed, read(SETUP))).toBe(false);
  });

  it('rejects the best-effort mint the visual gate used to report for', () => {
    const before = [
      'async function ensureRuntimeSecretHeader(page) {',
      '  try {',
      '    await resolveProjectSecretHeader(page.request, DEFAULT_PROJECT_ID);',
      '  } catch (error) {',
      '    console.warn(`[auth.setup] could not pre-mint the project secret header`);',
      '  }',
      '}',
    ].join('\n');
    expect(runtimeSecretHeaderSeeded(read(SEED_SCRIPT), before)).toBe(false);
  });

  it('rejects an assertion that swallows its own failure', () => {
    const swallowed = read(SETUP).replace(
      'expect(value, explain).toBeTruthy();',
      'if (!value) console.warn(explain);',
    );
    expect(runtimeSecretHeaderSeeded(read(SEED_SCRIPT), swallowed)).toBe(false);
  });
  it('rejects a setup that mints through the resolver instead of reading', () => {
    const setup = read(SETUP)
      .replace(
        "import { readProjectSecretHeader, SECRETS_HEADER_NAME } from './fixtures/api';",
        "import { resolveProjectSecretHeader, SECRETS_HEADER_NAME } from './fixtures/api';",
      )
      .replace(
        'await readProjectSecretHeader(page.request, DEFAULT_PROJECT_ID)',
        'await resolveProjectSecretHeader(page.request, DEFAULT_PROJECT_ID)',
      );
    expect(runtimeSecretHeaderSeeded(read(SEED_SCRIPT), setup)).toBe(false);
  });
});

/* ── rule 9 ─────────────────────────────────────────────────────────────── */

/**
 * A journey that WRITES a platform-wide flag must run in the `platform-flags`
 * projects, and nowhere else.
 *
 * ## The failure
 *
 * `withPlatformFlagLock` (e2e/fixtures/platformFlags.ts) is a mutex over rows
 * that are ONE row for the whole deployment. Under `fullyParallel: true` and
 * four workers, seven spec files queued for it, and every journey added to the
 * set lengthened the queue. Two shapes came out of that, and both were read as
 * product defects on PR #947 and #957:
 *
 *  - starvation, which raising the per-test budget to the lock's documented
 *    worst case (210 s) moved rather than removed;
 *  - MUTUAL EXCLUSION BREAKING. Measured on run 35278339078,
 *    `E2E (webkit-1of2)`, 44 s in: ELITEA-0017 wrote "Block Agent Publishing"
 *    on, reloaded, and read it back OFF, from INSIDE the lock. A queue cannot
 *    produce that — only a second writer in the window can.
 *
 * The correction is a project per engine with `workers: 1`, so a CI leg never
 * has a second writer for the lock to exclude. That is a property of the
 * SUITE, not of any screen: no journey can state it, and the next flag-writing
 * journey will be written by someone who has never read this file. Hence a
 * rule rather than a comment.
 *
 * ## The four properties
 *
 *  1. every spec that calls `withPlatformFlagLock(` is matched by the config's
 *     `PLATFORM_FLAG_JOURNEYS` list — the gate SCANS for the call rather than
 *     trusting the list, so a new writer in a sharded project fails here and
 *     not as somebody else's flaky journey;
 *  2. both engine projects `testIgnore` that list, so nothing runs twice and
 *     the sharded legs carry no writer at all;
 *  3. each flag project pins `workers: 1`. `fullyParallel: false` alone does
 *     not cap workers — Playwright still puts each FILE on its own worker,
 *     which is the arrangement being corrected;
 *  4. CI RUNS THEM. A project no workflow names is the dead-wiring shape this
 *     repository keeps meeting, and it would read as "the flaky journeys went
 *     away" — because they would simply have stopped running.
 *
 * Property 4 needs this file to RUN when that workflow changes, and ci-web.yml
 * — which owns the `scripts` vitest project — does not fire on
 * `.github/workflows/ci-web-e2e.yml`. So ci-web-e2e.yml runs this one file
 * itself, as a step of every `e2e` leg: a leg that deleted itself cannot check
 * anything, and the legs that remain can. The step carries the same note.
 *
 * The READERS (`readsPlatformFlags`) deliberately stay in the sharded
 * projects: the shared side never waits for another reader, and with every
 * writer moved out there is no writer to wait for. This rule says nothing
 * about them on purpose.
 */
const E2E_WORKFLOW = '../../.github/workflows/ci-web-e2e.yml';
const PLATFORM_FLAG_PROJECTS = ['platform-flags', 'platform-flags-webkit'];

/**
 * A legs list in the matrix-text shape the readers in this file take. The
 * compose legs are scripts/ci/e2e-legs.mjs's LEGS, not text in
 * ci-web-e2e.yml: its e2e and chat-stream-rust matrices are `fromJSON` of
 * the list a run needs, so a leg the run does not need starts no runner.
 */
export function legsAsMatrix(job, legs) {
  const quoted = new Set(['shard', 'weights']);
  return [
    `  ${job}:`,
    '    strategy:',
    '      matrix:',
    '        include:',
    ...legs.flatMap((leg) =>
      Object.entries(leg).map(([key, value], i) => `          ${i === 0 ? '- ' : '  '}${key}: ${quoted.has(key) ? `"${value}"` : value}`),
    ),
  ].join('\n');
}

/** The compose legs, every lane, as matrix text. */
const COMPOSE_LEGS = [legsAsMatrix('e2e', LEGS.e2e), legsAsMatrix('chat-stream-rust', LEGS['chat-stream-rust'])].join('\n');

/** Every journey spec whose CODE takes the writer half of the lock. */
export function platformFlagWriters(specs) {
  return specs
    .filter(([, source]) =>
      source
        .split('\n')
        .map((line) => line.trim())
        // A header that explains the lock is prose, not a call — and a rule
        // that read prose could only be satisfied by deleting the account.
        .filter((line) => !line.startsWith('*') && !line.startsWith('//') && !line.startsWith('/*'))
        .some((line) => line.includes('withPlatformFlagLock(')),
    )
    .map(([path]) => path);
}

/**
 * The `PLATFORM_FLAG_JOURNEYS` entries, as real RegExps.
 *
 * Built from the literals rather than compared as text: the config states the
 * membership as a MATCH, and a gate that compared strings would pass a list
 * whose regex cannot match the path it was written for.
 */
export function platformFlagProjectPatterns(configSource) {
  const start = configSource.indexOf('const PLATFORM_FLAG_JOURNEYS = [');
  if (start < 0) return [];
  const block = configSource.slice(start, configSource.indexOf('];', start));
  return [...block.matchAll(/\/(?:[^/\\\n]|\\.)+\//g)].map(
    (match) => new RegExp(match[0].slice(1, -1)),
  );
}

/** The writers the config leaves in the sharded projects. */
export function writersOutsideTheFlagProjects(configSource, writers) {
  const patterns = platformFlagProjectPatterns(configSource);
  return writers.filter((path) => !patterns.some((pattern) => pattern.test(path)));
}

/** The lines inside one project's own block, or `[]` when it has no block. */
function projectBlockLines(source, name) {
  const lines = source.split('\n');
  const start = lines.findIndex((line) => new RegExp(`name:\\s*'${name}'`).test(line));
  if (start === -1) return [];
  const indent = (lines[start].match(/^\s*/) ?? [''])[0].length;
  const body = [];
  for (let index = start; index < lines.length; index += 1) {
    body.push(lines[index]);
    const closes =
      index > start &&
      /^\s*\},?\s*$/.test(lines[index]) &&
      (lines[index].match(/^\s*/) ?? [''])[0].length < indent;
    if (closes) break;
  }
  return body;
}

/** Does every flag project exist, run the list, and cap itself at one worker? */
export function flagProjectsAreSerial(configSource) {
  return PLATFORM_FLAG_PROJECTS.every((name) => {
    const block = projectBlockLines(configSource, name).join('\n');
    if (block === '') return false;
    return (
      /testMatch:\s*PLATFORM_FLAG_JOURNEYS/.test(block) &&
      /workers:\s*1\b/.test(block) &&
      /fullyParallel:\s*false/.test(block)
    );
  });
}

/** Both engine projects must spread the list into their own `testIgnore`. */
export function bothEnginesIgnoreTheFlagJourneys(configSource) {
  return (
    (configSource.match(/^\s*\.\.\.PLATFORM_FLAG_JOURNEYS,$/gm) ?? []).length === 2 &&
    ['chromium', 'webkit'].every((name) =>
      projectBlockLines(configSource, name).join('\n').includes('...PLATFORM_FLAG_JOURNEYS,'),
    )
  );
}

/** Which flag projects the E2E workflow actually runs as a matrix leg. */
export function flagProjectsWiredIntoCI(workflowSource) {
  return PLATFORM_FLAG_PROJECTS.filter((name) =>
    new RegExp(`^\\s*- engine:\\s*${name}\\s*$`, 'm').test(workflowSource),
  );
}

describe('#957 — a flag-writing journey must not queue behind three others', () => {
  it('every writer is matched by the platform-flags project list', () => {
    const writers = platformFlagWriters(journeySpecs());
    // A rule whose input can be empty is a rule that passes by finding
    // nothing: the writers exist, and this is what says so.
    expect(writers.length).toBeGreaterThan(0);
    expect(writersOutsideTheFlagProjects(read('playwright.config.ts'), writers)).toEqual([]);
  });

  it('both engine projects ignore that list, so nothing runs twice', () => {
    expect(bothEnginesIgnoreTheFlagJourneys(read('playwright.config.ts'))).toBe(true);
  });

  it('each flag project caps itself at one worker', () => {
    expect(flagProjectsAreSerial(read('playwright.config.ts'))).toBe(true);
  });

  it('the compose legs run both flag projects as their own legs', () => {
    expect(flagProjectsWiredIntoCI(COMPOSE_LEGS)).toEqual(PLATFORM_FLAG_PROJECTS);
  });

  it('ci-web-e2e.yml takes both legged matrices from the computed lists, not literal text', () => {
    const workflow = read(E2E_WORKFLOW);
    expect(workflow).toContain('include: ${{ fromJSON(inputs.e2e-legs || needs.build-once.outputs.e2e-legs) }}');
    expect(workflow).toContain(
      'include: ${{ fromJSON(inputs.chat-stream-rust-legs || needs.build-once.outputs.chat-stream-rust-legs) }}',
    );
    // No literal leg left behind for the computed list to disagree with.
    expect(shardLegsWithWeights(workflow)).toEqual([]);
    expect(workflow).not.toMatch(/^\s*- engine:/m);
  });

  it('rejects a new flag-writing journey left in the sharded projects', () => {
    const newcomer = [
      'test(\'J99: a new platform switch\', async ({ page }) => {',
      '  await withPlatformFlagLock(async () => {',
      '    await page.goto(BASE_URL + \'/admin/app/features\');',
      '  });',
      '});',
    ].join('\n');
    const writers = platformFlagWriters([['e2e/journeys/admin/admin.new-switch.spec.ts', newcomer]]);
    expect(writers).toEqual(['e2e/journeys/admin/admin.new-switch.spec.ts']);
    expect(writersOutsideTheFlagProjects(read('playwright.config.ts'), writers)).toEqual([
      'e2e/journeys/admin/admin.new-switch.spec.ts',
    ]);
  });

  it('reads the fixture header that explains the lock as prose', () => {
    const commentOnly = [
      '/**',
      ' * Tests call withPlatformFlagLock( to take the writer half.',
      ' */',
      '// withPlatformFlagLock( is the writer; readsPlatformFlags is the reader.',
    ].join('\n');
    expect(platformFlagWriters([['e2e/journeys/admin/admin.prose.spec.ts', commentOnly]])).toEqual(
      [],
    );
  });

  it('rejects the shape the suite had, with the writers in chromium and webkit', () => {
    const before = [
      '      name: \'chromium\',',
      '      testIgnore: [',
      '        FIXTURE_ISOLATION_JOURNEY,',
      '      ],',
      '    },',
      '    {',
      '      name: \'webkit\',',
      '      testIgnore: [',
      '        FIXTURE_ISOLATION_JOURNEY,',
      '      ],',
      '    },',
    ].join('\n');
    expect(platformFlagProjectPatterns(before)).toEqual([]);
    expect(bothEnginesIgnoreTheFlagJourneys(before)).toBe(false);
    expect(flagProjectsAreSerial(before)).toBe(false);
    expect(
      writersOutsideTheFlagProjects(before, ['e2e/journeys/admin/admin.branding.spec.ts']),
    ).toEqual(['e2e/journeys/admin/admin.branding.spec.ts']);
  });

  it('rejects a flag project that only turns fullyParallel off', () => {
    const before = [
      '    {',
      '      name: \'platform-flags\',',
      '      testMatch: PLATFORM_FLAG_JOURNEYS,',
      '      fullyParallel: false,',
      '    },',
      '    {',
      '      name: \'platform-flags-webkit\',',
      '      testMatch: PLATFORM_FLAG_JOURNEYS,',
      '      workers: 1,',
      '      fullyParallel: false,',
      '    },',
    ].join('\n');
    expect(flagProjectsAreSerial(before)).toBe(false);
  });

  it('rejects a list whose regex cannot match the spec it names', () => {
    // The literal is present, and it is wrong: `admin/admin.branding` is not
    // how the path reads. A gate that compared text would accept this.
    const typo = [
      'const PLATFORM_FLAG_JOURNEYS = [',
      '  /journeys\\/admin\\/branding\\.spec\\.ts/,',
      '];',
    ].join('\n');
    expect(platformFlagProjectPatterns(typo)).toHaveLength(1);
    expect(
      writersOutsideTheFlagProjects(typo, ['e2e/journeys/admin/admin.branding.spec.ts']),
    ).toEqual(['e2e/journeys/admin/admin.branding.spec.ts']);
  });

  it('rejects a workflow that defines the projects and runs neither', () => {
    const before = [
      '      matrix:',
      '        include:',
      '          - engine: chromium',
      '            leg: chromium',
      '          - engine: webkit',
      '            leg: webkit-1of2',
    ].join('\n');
    expect(flagProjectsWiredIntoCI(before)).toEqual([]);
  });

  it('rejects a workflow that wires only one of the two engines', () => {
    const half = [
      '          - engine: platform-flags',
      '            leg: platform-flags',
    ].join('\n');
    expect(flagProjectsWiredIntoCI(half)).toEqual(['platform-flags']);
  });
});

/* ── rule 10 ────────────────────────────────────────────────────────────── */

/**
 * Every sharded leg in ci-web-e2e.yml must carry as many shard weights as its
 * shard denominator.
 *
 * ## Why this is a rule and not a comment
 *
 * The lanes are sharded by wall time, not by test count: `--shard` splits a
 * project into equal-sized ranges of TESTS, and neither the journeys nor the
 * chat lanes have anything like a uniform per-test cost. Measured on run
 * 35606872334 (PR #984) the two webkit legs took 383 and 382 tests and then
 * 23.2 and 83.1 minutes. `PWTEST_SHARD_WEIGHTS` moves the cut points, and the
 * weights in the workflow are the ones a duration-balanced split needs.
 *
 * Those weights are a SPEED knob. A wrong one costs minutes and no coverage:
 * every test still runs in exactly one shard, and a Playwright that stopped
 * reading the variable would fall back to the count split. There is exactly
 * one way to get it wrong loudly — `filterForShard` throws when the number of
 * weights does not equal `shard.total` — and that way is also the easy one:
 * changing a lane from three shards to four and leaving the weights alone.
 * Playwright refuses before it runs a test, so the whole lane reports a
 * harness error rather than a journey result.
 *
 * Checking it here costs nothing (the file is already parsed for rule 9) and
 * it runs on every `e2e` leg, which is what makes it cover an edit to the
 * workflow itself — ci-web.yml, which owns the `scripts` vitest project, does
 * not fire on `.github/workflows/ci-web-e2e.yml`.
 *
 * The rule says nothing about the weight VALUES: they are measurements, they
 * drift as specs are added, and a gate that pinned them would have to be
 * edited by whoever re-measures them, which is the same as not having one.
 */

/**
 * Every `shard: "i/N"` in a workflow, paired with the weights that are in
 * scope for it — the entry's own `weights:` when the matrix carries one, else
 * the job-level `PWTEST_SHARD_WEIGHTS`.
 *
 * Read line by line rather than by parsing YAML: this file already reads the
 * workflow as text for rule 9, and the two shapes in use are both flat (a
 * matrix `include:` entry, and a job `env:` key).
 */
export function shardLegsWithWeights(workflowSource) {
  const resolved = [];
  let pending = [];
  let current = null;
  let jobWeights = '';
  // RESOLVED AT THE END OF EACH JOB, not at the end of the file. A job's
  // `env:` block may be written after its `strategy:` (it is, on both chat
  // lanes), so a leg's default is not known when its `shard:` line is read —
  // and a single pass that resolved everything at EOF would hand every job
  // the LAST job's weights, which is the same reading mistake this whole rule
  // exists to catch.
  const closeJob = () => {
    for (const leg of pending) resolved.push({ ...leg, weights: leg.weights ?? jobWeights });
    pending = [];
    current = null;
    jobWeights = '';
  };
  for (const line of workflowSource.split('\n')) {
    if (/^ {2}[A-Za-z0-9_-]+:\s*$/.test(line)) closeJob();
    // A NEW MATRIX ENTRY ENDS THE PREVIOUS ONE'S CLAIM ON `weights:`. Without
    // this, the unsharded `platform-flags` entry's `weights: ""` was read as
    // the webkit 3/3 leg's, because that leg was simply the last one with a
    // `shard:` — the sharded leg then looked unweighted and this rule passed
    // it. An entry that declares no `shard:` must not be able to answer for
    // one that does.
    if (/^\s*- /.test(line)) current = null;
    const body = line.replace(/^(\s*)- /, '$1');
    const env = body.match(/^\s*PWTEST_SHARD_WEIGHTS:\s*"([^"]*)"\s*$/);
    if (env) jobWeights = env[1];
    const shard = body.match(/^\s*shard:\s*"(\d+)\/(\d+)"\s*$/);
    if (shard) {
      current = { shard: `${shard[1]}/${shard[2]}`, total: Number(shard[2]), weights: null };
      pending.push(current);
    }
    const entry = body.match(/^\s*weights:\s*"([^"]*)"\s*$/);
    if (entry && current) current.weights = entry[1];
  }
  closeJob();
  return resolved;
}

/** The legs whose weight count disagrees with their shard denominator. */
export function shardWeightMismatches(workflowSource) {
  return shardLegsWithWeights(workflowSource)
    .filter((leg) => leg.weights !== '')
    .filter((leg) => leg.weights.split(':').length !== leg.total)
    .map((leg) => `${leg.shard} has ${leg.weights.split(':').length} weight(s)`);
}

describe('a sharded lane must carry one weight per shard', () => {
  it('every sharded compose leg (scripts/ci/e2e-legs.mjs) agrees with its own denominator', () => {
    const workflow = COMPOSE_LEGS;
    // A rule whose input can be empty passes by finding nothing: the sharded
    // legs exist, and this is what says so.
    expect(shardLegsWithWeights(workflow).length).toBeGreaterThan(0);
    expect(shardWeightMismatches(workflow)).toEqual([]);
  });

  it('rejects a lane that grew a shard and kept the old weights', () => {
    const grown = [
      '    env:',
      '      PWTEST_SHARD_WEIGHTS: "61:16:33"',
      '    strategy:',
      '      matrix:',
      '        include:',
      '          - leg: 1of4',
      '            shard: "1/4"',
    ].join('\n');
    expect(shardWeightMismatches(grown)).toEqual(['1/4 has 3 weight(s)']);
  });

  it('reads a matrix entry\'s own weights in preference to the job default', () => {
    const perEntry = [
      '          - engine: webkit',
      '            shard: "1/3"',
      '            weights: "443:164:158"',
    ].join('\n');
    expect(shardWeightMismatches(perEntry)).toEqual([]);
  });

  it('says nothing about an unsharded leg', () => {
    const plain = ['          - engine: platform-flags', '            shard: ""'].join('\n');
    expect(shardLegsWithWeights(plain)).toEqual([]);
    expect(shardWeightMismatches(plain)).toEqual([]);
  });

  it('does not let an unsharded entry answer for the sharded one above it', () => {
    // The real matrix shape: three webkit legs, then `platform-flags` with an
    // empty `weights:`. A reader that attached that empty string to the last
    // leg with a `shard:` reported webkit 3/3 as unweighted and passed it,
    // which is this rule finding nothing and calling it correct.
    const matrix = [
      '          - engine: webkit',
      '            shard: "3/3"',
      '            weights: "443:164:158"',
      '          - engine: platform-flags',
      '            shard: ""',
      '            weights: ""',
    ].join('\n');
    expect(shardLegsWithWeights(matrix)).toEqual([
      { shard: '3/3', total: 3, weights: '443:164:158' },
    ]);
  });

  it('does not carry one job\'s weights into the next job', () => {
    const twoJobs = [
      '  chat-stream:',
      '    env:',
      '      PWTEST_SHARD_WEIGHTS: "50:28:6:26"',
      '  chat-stream-rust:',
      '    strategy:',
      '      matrix:',
      '        include:',
      '          - shard: "1/3"',
    ].join('\n');
    expect(shardWeightMismatches(twoJobs)).toEqual([]);
  });
});

const NATIVE_WORKFLOW = '../../.github/workflows/ci-web-e2e-native.yml';

/**
 * The `e2e` job's matrix entries, each as `engine leg shard weights`. Read
 * from the job's own block only (`  e2e:` to the next job), so another job's
 * matrix in the same file cannot answer for it.
 */
export function e2eMatrix(workflowSource) {
  const entries = [];
  let inJob = false;
  let current = null;
  for (const line of workflowSource.split('\n')) {
    if (/^ {2}[A-Za-z0-9_-]+:\s*$/.test(line)) inJob = line.trim() === 'e2e:';
    if (!inJob) continue;
    const field = line.match(/^\s*(- )?(engine|leg|shard|weights):\s*"?([^"]*?)"?\s*$/);
    if (!field) continue;
    if (field[1]) {
      current = {};
      entries.push(current);
    }
    if (current) current[field[2]] = field[3];
  }
  return entries.map((e) => [e.engine, e.leg, e.shard, e.weights].join(' '));
}

describe('the native legs run exactly what the compose legs run', () => {
  // ci-web-e2e-native.yml replaces ci-web-e2e.yml's e2e legs on a pull
  // request the pool runs. A leg, shard or weight that existed in only one of
  // the two would be a slice of the suite that runs on one kind of runner and
  // silently not on the other.
  it('the two e2e matrices are the same legs, shards and weights', () => {
    const compose = e2eMatrix(COMPOSE_LEGS);
    expect(compose.length).toBe(7);
    expect(e2eMatrix(read(NATIVE_WORKFLOW))).toEqual(compose);
  });

  it('the native workflow runs both flag projects and weights every shard', () => {
    const native = read(NATIVE_WORKFLOW);
    expect(flagProjectsWiredIntoCI(native)).toEqual(PLATFORM_FLAG_PROJECTS);
    expect(shardLegsWithWeights(native).length).toBeGreaterThan(0);
    expect(shardWeightMismatches(native)).toEqual([]);
  });

  it('rejects a native matrix that lost a leg', () => {
    const job = (legs) =>
      [
        '  e2e:',
        '    strategy:',
        '      matrix:',
        '        include:',
        ...legs.flatMap((l) => [`          - engine: ${l}`, `            leg: ${l}`]),
      ].join('\n');
    expect(e2eMatrix(job(['chromium', 'webkit']))).not.toEqual(e2eMatrix(job(['chromium'])));
  });

  it('reads only the e2e job, not a later job\'s matrix', () => {
    const two = ['  e2e:', '          - engine: chromium', '  visual:', '          - engine: webkit'].join('\n');
    expect(e2eMatrix(two)).toEqual(['chromium   ']);
  });
});

/**
 * Project 1 carries per-project permission rows, written by the seed AFTER
 * the migrations ran. Those rows suppress the central default-mode fallback,
 * so a route gated on a string the seed does not list answers 403 to every
 * persona. #1028 moved two gates to strings the seed did not list: the MCP
 * OAuth/DCR proxies (`models.applications.predict.post`) and the project
 * settings writes (`models.project_settings.edit`, admin only).
 */
describe('#1028 — project 1 grants the strings the new gates check', () => {
  const seed = () => read(SEED_SCRIPT);

  it('lists the agent run permission the MCP proxies check', () => {
    expect(seed()).toContain("('models.applications.predict.post')");
  });

  it('grants the project settings permission to the admin role only', () => {
    const grant = seed().match(
      /SELECT :'default_project'::uuid, r\.id, 'models\.project_settings\.edit'[\s\S]*?WHERE r\.project_id = :'default_project'::uuid AND r\.name = '([a-z]+)'/,
    );
    expect(grant, 'no admin-only grant of models.project_settings.edit to the default project').not.toBeNull();
    expect(grant?.[1]).toBe('admin');
    // A grant inside the broad VALUES list would reach the editor and viewer.
    expect(seed()).not.toContain("('models.project_settings.edit')");
  });
});

/* ── ADR-0059 R3.13a: the built-in role personas ────────────────────────── */

/** The six built-in administration roles with a declared set, in console order. */
const BUILT_IN_ADMIN_ROLES = [
  'super_admin',
  'admin',
  'llm_manager',
  'project_administrator',
  'security_auditor',
  'emergency_access',
];

/** `{ role, email }` of each entry of e2e/fixtures/adminPersonas.ts. */
export function declaredAdminPersonas(source) {
  return [...source.matchAll(/role:\s*'([a-z_]+)',\s*email:\s*'([^']+)'/g)].map((m) => ({ role: m[1], email: m[2] }));
}

/** `{ role, email }` of each row of the seed's `e2e_admin_personas` VALUES list. */
export function seededAdminPersonas(seed) {
  const start = seed.indexOf('INSERT INTO e2e_admin_personas (email, name, role) VALUES');
  if (start < 0) return [];
  const block = seed.slice(start, seed.indexOf(';', start));
  return [...block.matchAll(/\('([^']+)',\s*'[^']+',\s*'([a-z_]+)'\)/g)].map((m) => ({ role: m[2], email: m[1] }));
}

/** The addresses the seed provisions in the identity provider mock. */
export function oidcMockPersonaEmails(seed) {
  return [...seed.matchAll(/^\s*'([a-z0-9-]+@autotest\.local)\|[^']+'/gm)].map((m) => m[1]);
}

/**
 * Every problem with the personas: the declared list is not one persona per
 * built-in role, the seed's SQL rows or its identity provider users differ
 * from it, or the setup does not sign each in.
 */
export function adminPersonaProblems({ personas, seed, setup }) {
  const problems = [];
  const declared = declaredAdminPersonas(personas);
  const roles = declared.map((p) => p.role);
  if (JSON.stringify(roles) !== JSON.stringify(BUILT_IN_ADMIN_ROLES)) {
    problems.push(`declared roles ${JSON.stringify(roles)}, want ${JSON.stringify(BUILT_IN_ADMIN_ROLES)}`);
  }
  if (new Set(declared.map((p) => p.email)).size !== declared.length) problems.push('two personas share an address');
  const key = (list) => JSON.stringify([...list].map((p) => `${p.email}=${p.role}`).sort());
  if (key(seededAdminPersonas(seed)) !== key(declared)) problems.push('the seed SQL rows differ from adminPersonas.ts');
  const oidc = oidcMockPersonaEmails(seed);
  for (const persona of declared) {
    if (!oidc.includes(persona.email)) problems.push(`the identity provider mock has no ${persona.email}`);
  }
  if (!/for \(const persona of ADMIN_PERSONAS\)/.test(setup) || !/STORAGE_STATE\.personas\[persona\.role\]/.test(setup)) {
    problems.push('auth.setup.ts does not sign every persona in to its own storage state');
  }
  return problems;
}

describe('ADR-0059 R3.13a — one persona per built-in role, seeded and signed in', () => {
  const inputs = () => ({
    personas: read('e2e/fixtures/adminPersonas.ts'),
    seed: read(SEED_SCRIPT),
    setup: read('e2e/auth.setup.ts'),
  });

  it('declares six personas the seed creates and the setup signs in', () => {
    const current = inputs();
    expect(declaredAdminPersonas(current.personas)).toHaveLength(6);
    expect(adminPersonaProblems(current)).toEqual([]);
  });

  it('rejects a seed row with another role', () => {
    const current = inputs();
    const seed = current.seed.replace("'E2E Auditor', 'security_auditor'", "'E2E Auditor', 'admin'");
    expect(adminPersonaProblems({ ...current, seed })).toContain('the seed SQL rows differ from adminPersonas.ts');
  });

  it('rejects a persona the identity provider mock does not know', () => {
    const current = inputs();
    const seed = current.seed.replace("'e2e-emergency@autotest.local|E2E Emergency'", "'e2e-other@autotest.local|E2E Other'");
    expect(adminPersonaProblems({ ...current, seed })).toContain(
      'the identity provider mock has no e2e-emergency@autotest.local',
    );
  });

  it('rejects a list that misses a built-in role', () => {
    const current = inputs();
    const personas = current.personas.replace("role: 'emergency_access'", "role: 'viewer'");
    expect(adminPersonaProblems({ ...current, personas }).length).toBeGreaterThan(0);
  });

  it('rejects a setup that signs the personas in to one shared state', () => {
    const current = inputs();
    const setup = current.setup.replace('STORAGE_STATE.personas[persona.role]', 'STORAGE_STATE.admin');
    expect(adminPersonaProblems({ ...current, setup })).toContain(
      'auth.setup.ts does not sign every persona in to its own storage state',
    );
  });
});

/* ── rule 11 ────────────────────────────────────────────────────────────── */

/**
 * The sealed break-glass journey (ADR-0059 R2.7c, #2601) runs with the
 * identity provider STOPPED, and only through the verb that stops it.
 *
 * Four properties, each a way the journey could stop proving anything while
 * the checks list stays green:
 *
 *  1. its project exists, matches the spec, has no `dependencies` (`setup`
 *     signs in through the stopped provider) and `retries: 0` (the
 *     credential works once, so a retry could only fail);
 *  2. both engine projects ignore the spec, so it never runs beside the
 *     other journeys without the provider stopped, and never stops the
 *     provider under them;
 *  3. the verb stops oidc-mock before the command and starts it again in an
 *     EXIT trap, so a failed journey cannot leave the stack without its
 *     provider;
 *  4. CI RUNS IT, with the list reporter only: the HTML report titles each
 *     fill with its value, and it is uploaded. Also: ci-web-e2e.yml calls the verb with this project, on the
 *     smoke leg every run of its e2e job has. (Whether that job runs on a
 *     pull request is the lane filter's decision: scripts/ci/e2e-lane-filter.sh
 *     counts the sealed spec and the sealed sign-in code as image paths, and
 *     its own test holds that.)
 */
const SEALED_SPEC = 'e2e/journeys/admin/break-glass.sealed.spec.ts';

export function sealedJourneyProblems({ config, workflow, stack }) {
  const problems = [];
  const block = projectBlockLines(config, 'sealed-break-glass').join('\n');
  const pattern = config.match(/const SEALED_BREAK_GLASS_JOURNEY = \/((?:[^/\\\n]|\\.)+)\//);
  if (!pattern || !new RegExp(pattern[1]).test(SEALED_SPEC)) {
    problems.push('SEALED_BREAK_GLASS_JOURNEY does not match the spec');
  }
  if (block === '' || !/testMatch:\s*SEALED_BREAK_GLASS_JOURNEY/.test(block)) {
    problems.push('no sealed-break-glass project runs the spec');
  }
  if (/dependencies:/.test(block)) problems.push('the sealed-break-glass project depends on another project');
  if (!/retries:\s*0\b/.test(block)) problems.push('the sealed-break-glass project retries');
  if (
    !['chromium', 'webkit'].every((name) =>
      projectBlockLines(config, name).join('\n').includes('SEALED_BREAK_GLASS_JOURNEY,'),
    )
  ) {
    problems.push('an engine project does not ignore the sealed journey');
  }
  const verbStart = stack.indexOf('  sealed-break-glass)');
  const verb = verbStart < 0 ? '' : stack.slice(verbStart, stack.indexOf('\n    ;;', verbStart));
  const stop = verb.indexOf('stack_stop_service oidc-mock');
  const run = verb.indexOf('"$@" ||');
  if (stop < 0 || run < 0 || stop > run) problems.push('the verb does not stop oidc-mock before the command');
  if (!/trap sealed_restore EXIT/.test(verb) || !/sealed_restore\(\)[\s\S]*stack_start_service oidc-mock/.test(verb)) {
    problems.push('the verb does not start oidc-mock again in an EXIT trap');
  }
  const step = workflow.match(/if: \$\{\{ matrix\.leg == '([^']+)' \}\}[\s\S]{0,400}?e2e-stack\.sh sealed-break-glass/);
  if (!step || !/--project=sealed-break-glass\b/.test(workflow)) {
    problems.push('ci-web-e2e.yml does not run the sealed journey');
  } else if (step[1] !== SMOKE_LEG.e2e) {
    problems.push(`ci-web-e2e.yml runs the sealed journey on ${step[1]}, not on the smoke leg ${SMOKE_LEG.e2e}`);
  }
  const command = workflow.match(/npx playwright test --project=sealed-break-glass[^\n]*/)?.[0] ?? '';
  if (command !== '' && (!/--reporter=list\b/.test(command) || /--reporter=[^\s]*html/.test(command))) {
    problems.push('ci-web-e2e.yml runs the sealed journey with a reporter that records the credential');
  }
  if (!/trace:\s*'off'/.test(block)) problems.push('the sealed-break-glass project records a trace');
  return problems;
}

/* ── rule 11b ─────────────────────────────────────────────────────────────
 *
 * The SAML journeys (#3459) need the saml-idp mock and secure cookies, which
 * only `e2e-stack.sh saml` arranges. So: both engine projects ignore them,
 * the `saml` project never retries (a retry signs in again, a second session
 * row the verb's check refuses), and the verb restores elitea-main in an
 * EXIT trap.
 */
export function samlJourneyProblems({ config, stack }) {
  const problems = [];
  const block = projectBlockLines(config, 'saml').join('\n');
  if (block === '' || !/testMatch:\s*SAML_JOURNEYS/.test(block)) problems.push('no saml project runs the SAML journeys');
  if (!/retries:\s*0\b/.test(block)) problems.push('the saml project retries');
  if (!['chromium', 'webkit'].every((name) => projectBlockLines(config, name).join('\n').includes('SAML_JOURNEYS,'))) {
    problems.push('an engine project does not ignore the SAML journeys');
  }
  const verbStart = stack.indexOf('  saml)');
  const verb = verbStart < 0 ? '' : stack.slice(verbStart, stack.indexOf('\n    ;;', verbStart));
  if (!/trap saml_restore EXIT/.test(verb) || !/saml_restore\(\)[\s\S]*stack_recreate_wait elitea-main/.test(verb)) {
    problems.push('the saml verb does not restore elitea-main in an EXIT trap');
  }
  return problems;
}

describe('#3459 — the SAML journeys run only through the saml verb, once', () => {
  const inputs = () => ({ config: read('playwright.config.ts'), stack: read(SEED_SCRIPT) });

  it('holds', () => {
    expect(samlJourneyProblems(inputs())).toEqual([]);
  });

  it('rejects a retrying project, an engine project that runs them, and a restore only on success', () => {
    const current = inputs();
    const config = current.config
      .replace('      testMatch: SAML_JOURNEYS,\n      retries: 0,', '      testMatch: SAML_JOURNEYS,\n      retries: 2,')
      .replace('        SAML_JOURNEYS,\n', '');
    const stack = current.stack.replace('trap saml_restore EXIT', 'true');
    expect(samlJourneyProblems({ config, stack })).toEqual([
      'the saml project retries',
      'an engine project does not ignore the SAML journeys',
      'the saml verb does not restore elitea-main in an EXIT trap',
    ]);
  });
});

/* ── rule 11c ─────────────────────────────────────────────────────────────
 *
 * The administration MCP conformance journey (#3819) reads what the Go client
 * of conformance/adminmcp wrote, so it runs only after that client, on the
 * smoke leg: both engine projects ignore it, its project never retries (the
 * journey ends the sessions it was given), and ci-web-e2e.yml runs the client
 * and then the project in ONE step of that leg, with the client's variables
 * passed by name into its container (`docker run` starts from an empty
 * environment).
 */
export function adminMcpReadsProblems({ config, workflow }) {
  const problems = [];
  const block = projectBlockLines(config, 'admin-mcp-reads').join('\n');
  if (block === '' || !/testMatch:\s*ADMIN_MCP_READS_JOURNEY/.test(block)) problems.push('no admin-mcp-reads project runs the journey');
  if (!/retries:\s*0\b/.test(block)) problems.push('the admin-mcp-reads project retries');
  if (!['chromium', 'webkit'].every((name) => projectBlockLines(config, name).join('\n').includes('ADMIN_MCP_READS_JOURNEY,'))) {
    problems.push('an engine project does not ignore the admin MCP journey');
  }
  const step = workflow.match(
    /- name: Administration MCP conformance client[\s\S]*?if: \$\{\{ matrix\.leg == '([^']+)' \}\}([\s\S]*?)\n      - name:/,
  );
  if (!step) {
    problems.push('ci-web-e2e.yml has no step that runs the administration MCP client');
  } else {
    if (step[1] !== SMOKE_LEG.e2e) problems.push(`ci-web-e2e.yml runs the MCP client on ${step[1]}, not on the smoke leg ${SMOKE_LEG.e2e}`);
    const body = step[2];
    const client = body.indexOf('go test -tags conformance');
    const journey = body.indexOf('--project=admin-mcp-reads');
    if (client < 0 || journey < 0 || client > journey) problems.push('the MCP client does not run before the admin-mcp-reads project');
    for (const name of ['ELITEA_ADMINMCP_ORIGIN', 'ELITEA_ADMINMCP_EVIDENCE']) {
      if (!new RegExp(`-e ${name}=`).test(body)) problems.push(`the MCP client's container is not given ${name} with -e`);
    }
  }
  return problems;
}

describe('#3819 — the administration MCP journey runs after its Go client, on the smoke leg', () => {
  const inputs = () => ({ config: read('playwright.config.ts'), workflow: read(E2E_WORKFLOW) });

  it('holds', () => {
    expect(adminMcpReadsProblems(inputs())).toEqual([]);
  });

  it('rejects a retrying project and an engine project that runs the journey', () => {
    const current = inputs();
    const config = current.config
      .replace('      testMatch: ADMIN_MCP_READS_JOURNEY,\n      retries: 0,', '      testMatch: ADMIN_MCP_READS_JOURNEY,\n      retries: 2,')
      .replace('        ADMIN_MCP_READS_JOURNEY,\n', '');
    expect(adminMcpReadsProblems({ ...current, config })).toEqual([
      'the admin-mcp-reads project retries',
      'an engine project does not ignore the admin MCP journey',
    ]);
  });

  it('rejects a workflow that drops a variable of the client or never runs the client', () => {
    const current = inputs();
    const workflow = current.workflow.replace('-e ELITEA_ADMINMCP_EVIDENCE=', '-e UNRELATED=');
    expect(adminMcpReadsProblems({ ...current, workflow })).toContain(
      "the MCP client's container is not given ELITEA_ADMINMCP_EVIDENCE with -e",
    );
    const dropped = current.workflow.replace('go test -tags conformance -count=1', 'echo');
    expect(adminMcpReadsProblems({ ...current, workflow: dropped })).toContain(
      'the MCP client does not run before the admin-mcp-reads project',
    );
  });
});

describe('#2601 — the sealed journey runs with the identity provider stopped, and only then', () => {
  const inputs = () => ({ config: read('playwright.config.ts'), workflow: read(E2E_WORKFLOW), stack: read(SEED_SCRIPT) });

  it('holds all four properties', () => {
    expect(sealedJourneyProblems(inputs())).toEqual([]);
  });

  it('rejects an engine project that runs the spec', () => {
    const current = inputs();
    const config = current.config.replace('        SEALED_BREAK_GLASS_JOURNEY,\n', '');
    expect(sealedJourneyProblems({ ...current, config })).toContain(
      'an engine project does not ignore the sealed journey',
    );
  });

  it('rejects a project that depends on the setup or retries', () => {
    const current = inputs();
    const config = current.config.replace(
      "      testMatch: SEALED_BREAK_GLASS_JOURNEY,\n      retries: 0,",
      "      testMatch: SEALED_BREAK_GLASS_JOURNEY,\n      dependencies: ['setup'],\n      retries: 2,",
    );
    expect(sealedJourneyProblems({ ...current, config })).toEqual(
      expect.arrayContaining([
        'the sealed-break-glass project depends on another project',
        'the sealed-break-glass project retries',
      ]),
    );
  });

  it('rejects a verb that restores the provider only on success', () => {
    const current = inputs();
    const stack = current.stack.replace('trap sealed_restore EXIT', 'true');
    expect(sealedJourneyProblems({ ...current, stack })).toContain(
      'the verb does not start oidc-mock again in an EXIT trap',
    );
  });

  it('rejects a run that writes the HTML report or a trace', () => {
    const current = inputs();
    const workflow = current.workflow.replace('--project=sealed-break-glass --reporter=list', '--project=sealed-break-glass');
    const config = current.config.replace(/(name: 'sealed-break-glass'[\s\S]*?)trace: 'off',/, '$1');
    expect(sealedJourneyProblems({ ...current, workflow, config })).toEqual(
      expect.arrayContaining([
        'ci-web-e2e.yml runs the sealed journey with a reporter that records the credential',
        'the sealed-break-glass project records a trace',
      ]),
    );
  });

  it('rejects a workflow that never runs it', () => {
    const current = inputs();
    const workflow = current.workflow.replace('e2e-stack.sh sealed-break-glass', 'e2e-stack.sh logs');
    expect(sealedJourneyProblems({ ...current, workflow })).toContain('ci-web-e2e.yml does not run the sealed journey');
  });

  it('rejects a workflow that runs it on a leg some runs leave out', () => {
    const current = inputs();
    const workflow = current.workflow.replace(
      "if: ${{ matrix.leg == 'chromium-1of2' }}",
      "if: ${{ matrix.leg == 'webkit-1of3' }}",
    );
    expect(sealedJourneyProblems({ ...current, workflow })).toContain(
      'ci-web-e2e.yml runs the sealed journey on webkit-1of3, not on the smoke leg chromium-1of2',
    );
  });
});
