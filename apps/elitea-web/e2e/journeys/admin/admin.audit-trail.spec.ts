/**
 * Journey 29: The admin Audit Trail reads the real audit table, and the trace
 *             and span views disagree the way they should (JRNY-029)
 *
 * ## Why this journey needs to exist at all
 *
 * Before unit A14, two of this page's four endpoints were stubs
 * (`{"items":[],"total":0}` and `{"data":[]}`, request discarded, database
 * untouched) and the other two had no route. A journey that only asserted "the
 * page loads" or "a table is present" would have passed against that. So every
 * assertion below is against SEEDED ROWS — `scripts/e2e-stack.sh seed` writes
 * four `centry.audit_events` rows forming two traces, and none of those strings
 * exists anywhere in the bundle.
 *
 * The load-bearing assertion is the LAST one: the same four rows are 2 rows in
 * the Traces view and 4 in the Spans view. A stub, a client-side grouping, or a
 * view that quietly queried the wrong endpoint all collapse that difference.
 */
import { readFileSync } from 'node:fs';

import { test as adminTest, expect, type Page } from '@playwright/test';

import { checkA11y } from '../../fixtures/axe';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { signInThroughOidc } from '../../fixtures/session';
import { AUDIT_FIXTURE_ANCHOR, BASE_URL, E2E_TIMEZONE, STORAGE_STATE } from '../../../playwright.config';

adminTest.use({ storageState: STORAGE_STATE.admin });

/** Seeded by `scripts/e2e-stack.sh seed` — see its "audit trail fixture" block. */
const SEEDED_ROOT_ACTION = 'POST /admin/legal_holds/e2e';
const SEEDED_SECOND_TRACE = 'session.start/e2e';
const SEEDED_HOLD_SPAN = 'legal_hold.create/e2e';
const SEEDED_ERROR_SPAN = 'PUT /admin/retention/e2e';

/**
 * The substring every seeded action carries and no platform-emitted row does.
 *
 * `centry.audit_events` is no longer a table only the seeder writes: elitea-main
 * emits a row for every administrative and security-relevant request
 * (services/elitea-main/internal/api/middleware/audit.go), so the other admin
 * journeys running against this stack — user suspend, invite, permission
 * refusals — land rows in the same `Today` window this page opens on. A count
 * of ALL rows is therefore no longer a count of the fixture, and asserting one
 * would make this journey fail on whatever else the suite happened to do first.
 *
 * So every count below is taken over rows the SERVER narrowed to the fixture.
 * The leading slash is what makes the token exclusive: the seeded actions are
 * `POST /admin/legal_holds/e2e`, `legal_hold.create/e2e`,
 * `PUT /admin/retention/e2e`, `session.start/e2e`, while the
 * emitted rows carry `PUT /api/v2/admin/...` actions and the persona address
 * `e2e-admin@autotest.local` — which a bare `e2e` would match and this does not.
 * The search filter is server-side (it ILIKEs action, entity_name, http_route
 * and the email resolved from the account), so this narrows the query, not the
 * rendered page.
 */
const SEEDED_ACTION_TOKEN = '/e2e';

/* ── the day this page is asked about (issue #214) ────────────────────────────
 *
 * This page opens on a `Today` preset — `DEFAULT_PRESET` in
 * `src/pages/admin/auditFormat.ts` — and sends the browser's local midnight to
 * the server as `date_from`. So every assertion below depends on the browser
 * and the seed agreeing about which day it is, and NOTHING made them agree:
 *
 *  - the seed runs once, at the front of the run; this journey asserts minutes
 *    or hours later. A run that seeded at 23:59 and arrived here at 00:01 read
 *    an empty table, and reported it as "no audit rows rendered" — the same
 *    symptom the page being broken would produce.
 *  - the two even measured the day in different zones: the browser in the
 *    runner's, the seed in the postgres session's.
 *
 * Both are removed rather than papered over. `E2E_TIMEZONE` pins one zone for
 * both sides (see playwright.config.ts), and `seedAnchor` below pins one
 * INSTANT: the seed publishes the timestamps it actually wrote, and each test
 * freezes its browser clock just past the last of them. The window then holds
 * the rows by construction, at any hour, on either side of any midnight.
 *
 * Not solved by widening the filter — that would stop exercising the default
 * preset an operator actually arrives on, which is the thing worth testing.
 * Not solved by `retries` either: after midnight every attempt reads the same
 * empty window, so the suite would fail three times or pass an hour later, and
 * either way the signal would be the time of day rather than the code.
 */
interface AuditFixtureAnchor {
  readonly timeZone: string;
  readonly rows: number;
  readonly firstRow: string;
  readonly lastRow: string;
  readonly localDay: string;
}

function seedAnchor(): AuditFixtureAnchor {
  let raw: string;
  try {
    raw = readFileSync(AUDIT_FIXTURE_ANCHOR, 'utf8');
  } catch {
    throw new Error(
      `The audit fixture anchor is missing: ${AUDIT_FIXTURE_ANCHOR}\n` +
        'Journey 29 pins its clock to the day the audit rows were seeded on, and the seed ' +
        'writes that day out. Run `./scripts/e2e-stack.sh seed` against the stack under test.',
    );
  }
  const anchor = JSON.parse(raw) as AuditFixtureAnchor;
  expect(
    anchor.rows,
    `The seed reported ${anchor.rows} audit rows, not 4. The stack this run is pointed at was ` +
      'seeded without them, so the table below would be empty for a reason that has nothing to ' +
      'do with the page.',
  ).toBe(4);
  return anchor;
}

/**
 * Open the audit trail with the browser's clock frozen one minute after the
 * last seeded row, and report the window the page will therefore ask for.
 *
 * `setFixedTime`, not `install`: it fixes `Date.now()` and `new Date()` and
 * leaves every timer running, so react-query, MUI and the SSE transport behave
 * exactly as they do in an unfrozen run. Only the page's idea of "now" moves,
 * which is the one thing this journey needs to hold still.
 *
 * One minute AFTER the last row, so all four rows are in the past — an audit
 * trail showing events from the future would be a strange thing to assert
 * against. The seed's own clamp keeps the four rows inside a single local day,
 * so this instant is on that day too.
 */
async function openAuditTrail(
  page: Page,
  scopeToken: string = SEEDED_ACTION_TOKEN,
): Promise<{ anchor: AuditFixtureAnchor; emptyWindowHint: string }> {
  const anchor = seedAnchor();
  const frozenNow = new Date(new Date(anchor.lastRow).getTime() + 60_000);
  await page.clock.setFixedTime(frozenNow);

  const emptyWindowHint =
    `The four seeded audit rows must be inside the page's default \`Today\` window. ` +
    `The seed wrote them on ${anchor.localDay} in ${anchor.timeZone} ` +
    `(${anchor.firstRow} … ${anchor.lastRow}), and this browser's clock is frozen at ` +
    `${frozenNow.toISOString()} in ${E2E_TIMEZONE}. An empty table here means the window and ` +
    `the fixture are on different days (#214), not that the page failed to read the database.`;

  // Registered BEFORE the navigation: the listing goes out as the page mounts,
  // and this is the only place the window the page CHOSE is visible. Reading it
  // back off the filter fields would read what the page renders, not what it
  // asked the server for.
  const listing = page.waitForRequest(
    (r) => r.url().includes('/elitea_core/audit_traces/administration') && r.method() === 'GET',
  );
  const response = await page.goto(BASE_URL + '/admin/app/audit', { waitUntil: 'domcontentloaded' });
  expect(response?.status(), 'the admin SPA must serve the audit route, not 404').toBeLessThan(400);

  // The seed measured the day in `anchor.timeZone`; the page measures it in the
  // zone the browser reports. A mismatch means playwright.config.ts stopped
  // pinning `timezoneId`, and this journey would go back to passing for all but
  // twenty minutes of the day. Say so here rather than at midnight.
  const browserZone = await page.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone);
  expect(
    browserZone,
    `The browser is in ${browserZone} and the seed measured its day in ${anchor.timeZone}. ` +
      'Both must read `E2E_TZ`: playwright.config.ts pins the browser, scripts/e2e-stack.sh ' +
      'anchors the fixture.',
  ).toBe(anchor.timeZone);

  // The page must still be opening on its DEFAULT preset, and that default must
  // still contain the fixture. Without this the journey could keep passing over
  // a page that had quietly stopped opening on `Today`, or over a fixture that
  // had drifted out of it — and the only symptom of either is an empty table.
  const requested = new URL((await listing).url()).searchParams;
  const dateFrom = requested.get('date_from');
  const dateTo = requested.get('date_to');
  expect(dateFrom, 'the listing must carry the default window as `date_from`').not.toBeNull();
  expect(dateTo, 'the listing must carry the default window as `date_to`').not.toBeNull();
  expect(
    new Date(String(dateFrom)).getTime(),
    `The page asked for events from ${dateFrom}, which is after the first seeded row ` +
      `${anchor.firstRow}. ${emptyWindowHint}`,
  ).toBeLessThanOrEqual(new Date(anchor.firstRow).getTime());
  expect(
    new Date(String(dateTo)).getTime(),
    `The page asked for events up to ${dateTo}, which is before the last seeded row ` +
      `${anchor.lastRow}. ${emptyWindowHint}`,
  ).toBeGreaterThanOrEqual(new Date(anchor.lastRow).getTime());

  await scopeToSeededFixture(page, scopeToken);
  return { anchor, emptyWindowHint };
}

/**
 * Narrow the page to the seeded rows, server-side, and wait for the answer.
 *
 * Applied AFTER the default-window assertions above, so the journey still
 * proves the page opens on `Today` with the fixture inside it — the search only
 * removes the rows the platform's own audit emitter writes into that same
 * window.
 */
async function scopeToSeededFixture(page: Page, token: string): Promise<void> {
  const scoped = page.waitForResponse(
    (r) =>
      r.url().includes('/elitea_core/audit_traces/administration') &&
      new URL(r.url()).searchParams.get('search') === token,
  );
  await page.getByTestId('admin-audit-search').fill(token);
  expect((await scoped).status(), 'the scoped trace listing must be authorised server-side').toBe(200);
}

adminTest('J29: the audit trail lists seeded traces, and expands one into its spans', async ({ page }) => {
  const { emptyWindowHint } = await openAuditTrail(page);

  // From the DATABASE. The reads are gated server-side on
  // `models.admin.audit_trail.view`; the admin persona holds it via the seed,
  // so a 403 here would mean the gate and the seed have drifted apart.
  await expect(page.getByText(SEEDED_ROOT_ACTION), emptyWindowHint).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText(SEEDED_SECOND_TRACE), emptyWindowHint).toBeVisible();
  // The rows are product-shaped (ADR-0058 E10.5b): a browser session row and
  // an administrative request are both traces in the default view, with no
  // tab or type filter changed. The row stored with no trace id is J29d's.

  // The empty state and the table are mutually exclusive branches. Both stubs
  // this page replaced would land here.
  await expect(page.getByText('No traces found')).toHaveCount(0);

  // The trace row reports the SERVER's aggregate over the trace's three spans,
  // which no client-side count of the (still collapsed) panel could produce.
  const alphaRow = page.getByTestId('audit-trace-row').filter({ hasText: SEEDED_ROOT_ACTION });
  await expect(alphaRow).toBeVisible();
  await expect(alphaRow.getByText('3', { exact: true })).toBeVisible();

  // Expanding fetches only that trace's spans, lazily.
  await alphaRow.getByRole('button', { name: 'Expand trace' }).click();
  await expect(page.getByText(SEEDED_HOLD_SPAN)).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText(SEEDED_ERROR_SPAN)).toBeVisible();
  // The single-span trace's span is NOT pulled in: the panel is filtered by
  // trace_id, not showing whatever the last query happened to return.
  await expect(page.getByTestId('audit-trace-span-row')).toHaveCount(3);

  await checkA11y(page);
});

adminTest('J29b: the trace and span views report different counts for the same rows', async ({ page }) => {
  const { emptyWindowHint } = await openAuditTrail(page);
  await expect(page.getByText(SEEDED_ROOT_ACTION), emptyWindowHint).toBeVisible({ timeout: 20_000 });

  // Two traces over four spans. These are two different SERVER endpoints
  // answering two different questions; the seed is chosen so they cannot agree
  // by accident, and so a view wired to the wrong one is visible here.
  await expect(page.getByTestId('audit-trace-row')).toHaveCount(2);

  const [spanListing] = await Promise.all([
    page.waitForResponse(
      (r) => r.url().includes('/elitea_core/audit/administration') && r.request().method() === 'GET',
    ),
    page.getByRole('tab', { name: 'Spans' }).click(),
  ]);
  expect(spanListing.status(), 'the span listing must be authorised server-side').toBe(200);

  await expect(page.getByText(SEEDED_HOLD_SPAN)).toBeVisible({ timeout: 15_000 });
  await expect(page.getByTestId('audit-span-row')).toHaveCount(4);

  // The error span's status code is rendered from the row's own column. Every
  // field on this page was checked against the real table for exactly this
  // reason — the admin Users reference page rendered a chip from a column that
  // does not exist, so it showed one constant for every row.
  await expect(page.getByTestId('audit-span-row').filter({ hasText: SEEDED_ERROR_SPAN })).toContainText('403');
});

adminTest('J29c: the errors-only filter is applied by the server, not the browser', async ({ page }) => {
  const { emptyWindowHint } = await openAuditTrail(page);
  await expect(page.getByText(SEEDED_ROOT_ACTION), emptyWindowHint).toBeVisible({ timeout: 20_000 });

  await page.getByRole('tab', { name: 'Spans' }).click();
  await expect(page.getByTestId('audit-span-row')).toHaveCount(4);

  await page.getByLabel('Errors only').check();

  const [filtered] = await Promise.all([
    page.waitForResponse(
      (r) => r.url().includes('/elitea_core/audit/administration') && r.url().includes('is_error=true'),
    ),
    page.getByRole('button', { name: 'Apply', exact: true }).click(),
  ]);
  expect(filtered.status()).toBe(200);

  // One of the four seeded spans is an error. The listing is paginated
  // server-side over a table that is unbounded in production, so a client-side
  // filter would only ever narrow the page already loaded.
  await expect(page.getByTestId('audit-span-row')).toHaveCount(1);
  await expect(page.getByTestId('audit-span-row')).toContainText(SEEDED_ERROR_SPAN);
});

/** Seeded with NO trace id (the "one audit row stored with NO trace id" block of the seed). */
const SEEDED_UNTRACED_ACTION = 'device sign-in revoked e2e-untraced';

adminTest('J29d: a row stored with no trace id is a trace in the default Traces view', async ({ page }) => {
  // ADR-0058 E10.1. Before it, the Traces view read only rows with a trace id,
  // so every row of a writer that set none was invisible until an
  // administrator switched to Spans. The search only narrows the server's
  // answer to this row; the view, the tab and the type filter are the defaults.
  const listing = page.waitForResponse(
    (r) =>
      r.url().includes('/elitea_core/audit_traces/administration') &&
      new URL(r.url()).searchParams.get('search') === 'e2e-untraced',
  );
  const { emptyWindowHint } = await openAuditTrail(page, 'e2e-untraced');
  const requested = new URL((await listing).url()).searchParams;
  expect(requested.get('tab'), 'the default tab is the user tab').toBe('user');
  expect(requested.get('event_type'), 'no type filter is chosen').toBeNull();

  const row = page.getByTestId('audit-trace-row').filter({ hasText: SEEDED_UNTRACED_ACTION });
  await expect(row, emptyWindowHint).toBeVisible({ timeout: 20_000 });
  await expect(row.getByText('1', { exact: true })).toBeVisible();

  // Expanding it reads its one span through the row key the trace carries.
  await row.getByRole('button', { name: 'Expand trace' }).click();
  await expect(page.getByTestId('audit-trace-span-row')).toHaveCount(1, { timeout: 15_000 });
});

/**
 * Seeded as the retention handler writes a platform policy change (the "one
 * retention row" block of the seed): its entity name carries this token.
 */
const SEEDED_RETENTION_TOKEN = 'max 4242 days';

adminTest('J29g: a retention row is a trace in the default Traces view', async ({ page }) => {
  // ADR-0058 E10 exit criterion 1 (issue 3645). The retention handler writes
  // `retention` rows (retention.policy.update, .override.set,
  // .override.delete); before E10.2 neither tab asked for the type. As in
  // J29d the search only narrows the server's answer to the seeded row; the
  // view, the tab, the type filter and the window are the defaults.
  const listing = page.waitForResponse(
    (r) =>
      r.url().includes('/elitea_core/audit_traces/administration') &&
      new URL(r.url()).searchParams.get('search') === SEEDED_RETENTION_TOKEN,
  );
  const { emptyWindowHint } = await openAuditTrail(page, SEEDED_RETENTION_TOKEN);
  const response = await listing;
  const requested = new URL(response.url()).searchParams;
  expect(requested.get('tab'), 'the default tab is the user tab').toBe('user');
  expect(requested.get('event_type'), 'no type filter is chosen').toBeNull();
  const body = (await response.json()) as {
    rows?: { root_action?: string; root_event_type?: string; event_types?: string[] }[];
  };
  expect(body.rows ?? [], 'the default listing answers the seeded retention trace').toEqual([
    expect.objectContaining({
      root_action: 'retention.policy.update',
      root_event_type: 'retention',
      event_types: ['retention'],
    }),
  ]);

  const row = page.getByTestId('audit-trace-row').filter({ hasText: 'retention.policy.update' });
  await expect(row, emptyWindowHint).toBeVisible({ timeout: 20_000 });
  await expect(row.getByText('1', { exact: true })).toBeVisible();
});

interface ListedTrace {
  readonly root_action?: string;
  readonly start_time?: string;
  readonly user_email?: string | null;
}

/**
 * Opens the Audit Trail with nothing filtered and shows the row `isWanted` names, on whichever page it is.
 *
 * Not "on the first page": the listing is newest first, 50 rows a page, and the other journeys write rows meanwhile.
 * One of them wrote over 100 within 4 seconds and pushed the row this looks for to page 3, where a check of the
 * first page never finds it, however often it reloads. So the pages are read with the page's OWN default request
 * (only `offset` moves), and the page is then turned to the row.
 *
 * They are read through `page.request`, not from the page's response: the page may ask twice while it settles, and
 * the browser drops the body of the request it abandoned. Call it inside `toPass`: a row that moves to the next page
 * between the read and the click is found on the next attempt.
 */
async function showInDefaultListing(page: Page, action: string, isWanted: (row: ListedTrace) => boolean): Promise<void> {
  const listing = page.waitForRequest((r) => r.url().includes('/elitea_core/audit_traces/administration'));
  await page.goto(BASE_URL + '/admin/app/audit', { waitUntil: 'domcontentloaded' });
  const url = new URL((await listing).url());
  expect(url.searchParams.get('tab')).toBe('user');
  expect(url.searchParams.get('event_type')).toBeNull();
  expect(url.searchParams.get('search')).toBeNull();
  expect(url.searchParams.get('offset')).toBe('0');
  const pageSize = Number(url.searchParams.get('limit'));
  expect(pageSize).toBeGreaterThan(0);

  let pageIndex = -1;
  for (let index = 0, total = 1; pageIndex < 0 && index * pageSize < total; index += 1) {
    url.searchParams.set('offset', String(index * pageSize));
    const response = await page.request.get(url.toString());
    expect(response.status()).toBe(200);
    const body = (await response.json()) as { rows?: ListedTrace[]; total?: number };
    total = body.total ?? 0;
    if ((body.rows ?? []).some((row) => row.root_action === action && isWanted(row))) pageIndex = index;
  }
  expect(pageIndex, `the default listing carries the new ${action} row`).toBeGreaterThanOrEqual(0);

  for (let index = 1; index <= pageIndex; index += 1) {
    const turned = page.waitForResponse(
      (r) =>
        r.url().includes('/elitea_core/audit_traces/administration') &&
        new URL(r.url()).searchParams.get('offset') === String(index * pageSize),
    );
    await page.getByRole('button', { name: 'Next', exact: true }).click({ timeout: 10_000 });
    await turned;
  }
  await expect(page.getByTestId('audit-trace-row').filter({ hasText: action }).first()).toBeVisible({ timeout: 10_000 });
}

adminTest('J29e: a legal hold placed in the admin UI is on the Audit Trail with no filter changed', async ({ page }) => {
  // ADR-0058 E10.2. legal_hold rows were written, chained and exported, but
  // neither tab asked for the type, so the page could not show them.
  await page.goto(BASE_URL + '/admin/app/retention', { waitUntil: 'domcontentloaded' });
  await page.getByRole('tab', { name: 'Legal holds' }).click();
  await page.getByRole('button', { name: 'Place a legal hold' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('Scope').click();
  await page.getByRole('option', { name: 'User' }).click();
  // A user id no account has: the hold covers nothing the suite reads.
  await dialog.getByLabel('User id').fill('990001');
  await dialog.getByLabel('Reason').fill(`J29e audit trail check ${Date.now()}`);
  const [created] = await Promise.all([
    page.waitForResponse((r) => r.url().includes('/admin/legal_holds') && r.request().method() === 'POST'),
    dialog.getByRole('button', { name: 'Place hold' }).click(),
  ]);
  expect(created.status(), 'the legal hold must be placed').toBeLessThan(300);
  const placedAt = Date.now() - 60_000;

  // The recorder writes within a quarter second; reload until the row is in.
  await expect(async () => {
    await showInDefaultListing(page, 'legal_hold.create', (row) => new Date(String(row.start_time)).getTime() >= placedAt);
  }).toPass({ timeout: 20_000 });
});

const ADMIN_EMAIL = 'e2e-admin@autotest.local';

adminTest(
  'J29f: a browser sign-in is a session.start row on the Audit Trail with no filter changed',
  async ({ browser }) => {
    // ADR-0058 E10.3. The session relay (routine main.browser_session_audit,
    // every minute) turns each new server-side session into a session.start
    // row, timestamped at the sign-in. A sign-in of this test's own, in its own
    // context, so the row is new and the shared admin session is untouched.
    adminTest.setTimeout(240_000);
    const context = await browser.newContext({ storageState: undefined });
    const page = await context.newPage();
    try {
      const signedInAt = Date.now() - 5_000;
      await signInThroughOidc(page, ADMIN_EMAIL, '/admin/app/audit');

      // The relay writes within about a minute; reload the default view until
      // the row is in. Tab, type, search and window are the page's defaults.
      await expect(async () => {
        await showInDefaultListing(
          page,
          'session.start',
          (row) => row.user_email === ADMIN_EMAIL && new Date(String(row.start_time)).getTime() >= signedInAt,
        );
      }).toPass({ timeout: 180_000, intervals: [10_000] });
    } finally {
      await context.close();
    }
  },
);

/*
 * NOT COVERED here — deliberately, and each covered elsewhere or stated:
 *
 *  - the heatmap's drill-down. The seeded rows land in whichever 1-minute
 *    bucket the seed ran in, so a journey clicking a specific cell would be
 *    asserting against the clock. `src/pages/admin/AuditTrail.test.tsx`
 *    ("drills the tables into the exact bucket and duration band") asserts the
 *    date/duration bounds it sends against a fixed fixture, and
 *    `TestAuditHeatmapBucketsSpansByTimeAndDurationBand` in
 *    services/elitea-main asserts the bucketing itself against a real database.
 *  - the permission gate returning 403 for a persona WITHOUT
 *    `models.admin.audit_trail.view`. The E2E stack seeds one admin persona and
 *    the member persona has no admin-panel session at all;
 *    `TestRequireCentralPermissions*` in internal/api/middleware covers the
 *    gate's four branches.
 *  - sort order and pagination beyond one page — four seeded rows cannot fill a
 *    page. Covered by `TestAuditTrailPaginationIsStableAcrossTiedTimestamps`
 *    against a real database.
 *  - the nine other admin sections. Not ported yet — issue #200 lists them.
 */

adminTest('J29e: the export holds exactly the filtered rows, and is itself a row of the trail', async ({ page }) => {
  // ADR-0058 E5.17. The export takes the page's filters: narrowed to the seeded
  // fixture, the file holds its four spans and nothing the platform emitted.
  const { emptyWindowHint } = await openAuditTrail(page);
  await expect(page.getByText(SEEDED_ROOT_ACTION), emptyWindowHint).toBeVisible({ timeout: 20_000 });
  await page.getByRole('tab', { name: 'Spans' }).click();
  await expect(page.getByTestId('audit-span-row')).toHaveCount(4);

  const exported = page.waitForResponse((r) => r.url().includes('/elitea_core/audit_export/administration'));
  const download = page.waitForEvent('download');
  await page.getByTestId('admin-audit-export').click();
  await page.getByTestId('admin-audit-export-csv').click();
  const response = await exported;
  expect(response.status(), 'the export must be authorised and audited').toBe(200);
  expect(new URL(response.url()).searchParams.get('search')).toBe(SEEDED_ACTION_TOKEN);
  expect(response.headers()['x-audit-export-rows']).toBe('4');

  const file = readFileSync(await (await download).path(), 'utf8');
  const lines = file.trim().split(/\r?\n/);
  expect(lines[0]).toContain('user_email');
  expect(lines).toHaveLength(5);
  for (const action of [SEEDED_ROOT_ACTION, SEEDED_SECOND_TRACE, SEEDED_HOLD_SPAN, SEEDED_ERROR_SPAN]) {
    expect(file).toContain(action);
  }

  // The export wrote its own audit row before the file was sent. Read with no
  // date window: the page's clock is pinned to the seed's day, the row is not.
  const trail = await page.request.get(
    `${BASE_URL}/api/v2/elitea_core/audit/administration?search=audit.export&event_type=api&sort_by=timestamp&sort_order=desc`,
  );
  expect(trail.status()).toBe(200);
  const body = (await trail.json()) as { rows: { action: string; entity_name: string | null }[] };
  const own = body.rows.find((row) => row.action === 'audit.export');
  expect(own, 'the export is a row of the trail').toBeDefined();
  expect(own?.entity_name).toContain('csv, 4 rows');
});

adminTest('J29h: the "Made by" filter keeps the rows an agent made, with what the agent recorded', async ({ page }) => {
  await openAuditTrail(page, 'e2e');
  await page.getByRole('tab', { name: 'Spans' }).click();
  await openMuiSelect(page.getByRole('combobox', { name: 'Made by' }));
  await page.getByRole('option', { name: 'Any agent' }).click();
  const filtered = page.waitForResponse(
    (r) =>
      r.url().includes('/elitea_core/audit/administration') &&
      new URL(r.url()).searchParams.get('via') === 'any_agent',
  );
  await page.getByRole('button', { name: 'Apply', exact: true }).click();
  expect((await filtered).status()).toBe(200);

  const row = page.getByTestId('audit-span-row').filter({ hasText: 'e2e-agent-row' });
  await expect(row).toBeVisible({ timeout: 15_000 });
  await expect(row).toContainText('Client: E2E Agent');
  await expect(row).toContainText('Tool: plan_set_budget');
  await expect(row).toContainText('Plan: e2e-plan');
  await expect(page.getByTestId('audit-span-row').filter({ hasText: '/e2e' })).toHaveCount(0);

  // Removing the chip brings the rows of people back. Which of them stand on
  // the first page depends on the journeys that ran before (the search also
  // matches the test users' addresses), so any row the agent did not make will do.
  // The icon goes by MUI's class: its own test id exists in development builds only.
  const unfiltered = page.waitForResponse(
    (r) =>
      r.url().includes('/elitea_core/audit/administration') && !new URL(r.url()).searchParams.has('via'),
  );
  await page.getByTestId('audit-via-chip').locator('.MuiChip-deleteIcon').click();
  expect((await unfiltered).status()).toBe(200);
  await expect(page.getByTestId('audit-via-chip')).toHaveCount(0);
  await expect(page.getByTestId('audit-span-row').filter({ hasNotText: 'e2e-agent-row' }).first()).toBeVisible({
    timeout: 15_000,
  });
});
