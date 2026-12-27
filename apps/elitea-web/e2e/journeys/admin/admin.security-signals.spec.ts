/**
 * Journey: Console › Security signals (ADR-0058 decision 9).
 *
 * E5.3 (issue 2405): the administrator opens the item from the navigation,
 * the Overview tab opens, and it shows the counts the aggregates route
 * answers in the same session and the posture card. The stack's ledger
 * follows the journeys that ran before, so the counts are compared with the
 * route's own answer, never with a fixed number.
 *
 * E5.4a (issue 2406): the Signals tab opens on the real list route, and a
 * signal opens in the detail drawer. The e2e stack has a test-only signal key
 * (issue 3640), so its ledger holds real rows: `auth.setup.ts` seeds
 * `access.authz_denied` signals through the request path
 * (`e2e/fixtures/securitySignalSeed.ts`), and both journeys read them with no
 * route mock. A derived signal with contributing signals is not seeded, so
 * that case still serves the `v2.yaml` examples
 * (`e2e/fixtures/securitySignalListExample.ts`) over the real console.
 *
 * E5.4b (issue 2669) and E5.5b (issue 2670): the evidence link and the
 * triage, at the end of this file. E7.3 (issue 2431): Resolve, after them.
 *
 * E5.13c (issue 2675): the Rules tab, at the end of this file. An
 * administrator turns a rule off and the change is a row of the Audit Trail;
 * the rule is turned back on (a reset) so the stack's rules stay as seeded.
 *
 * E5.14c (issue 2677): an administrator throttles the person a signal names,
 * sees the throttle active on the Responses tab and ends it, at the end of
 * this file. The stack's ledger holds no signal (see E5.4a), so the signal,
 * the throttle and the response list are served from the `v2.yaml` examples
 * over the real console.
 */
import { test, expect } from '@playwright/test';

import { clickNavItem } from '../../fixtures/adminNavViews';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { SECURITY_RESPONSES_EXAMPLE } from '../../fixtures/securityResponsesExample';
import { SECURITY_SIGNAL_DETAIL_EXAMPLE, SECURITY_SIGNAL_LIST_EXAMPLE } from '../../fixtures/securitySignalListExample';
import { SEEDED_SIGNAL_TYPE, seededSignalId } from '../../fixtures/securitySignalSeed';
import { SECURITY_SIGNAL_AGGREGATES_EXAMPLE } from '../../fixtures/securitySignalsExample';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { testGuid } from '../../../scripts/lib/test-guids.mjs';

test.use({ storageState: STORAGE_STATE.admin });

interface Aggregates {
  readonly series: readonly { readonly count: number }[];
  readonly open_high_severity: number;
}

test('the overview opens for an administrator and shows the counts and the posture card', async ({ page }) => {
  const aggregates = page.waitForResponse(
    (r) => r.url().includes('/api/v2/console/security_signals/aggregates') && r.request().method() === 'GET',
  );
  const posture = page.waitForResponse(
    (r) => r.url().includes('/api/v2/console/security_signals/posture') && r.request().method() === 'GET',
  );
  await page.goto(`${BASE_URL}/console/audit`, { waitUntil: 'domcontentloaded' });
  await clickNavItem(page, 'security-signals');
  await expect(page).toHaveURL(/\/console\/app\/security\/signals$/);
  await expect(page.getByTestId('admin-nav-item-security-signals')).toHaveAttribute('aria-current', 'page');
  await expect(page.getByTestId('admin-security-signals-tab-overview')).toHaveAttribute('aria-selected', 'true');

  const counted = await aggregates;
  expect(counted.status(), await counted.text()).toBe(200);
  const body = (await counted.json()) as Aggregates;
  const total = body.series.reduce((sum, point) => sum + point.count, 0);
  await expect(page.getByTestId('security-count-open-high')).toHaveAttribute(
    'data-count',
    String(body.open_high_severity),
    { timeout: 20_000 },
  );
  await expect(page.getByTestId('security-count-total')).toHaveAttribute('data-count', String(total));
  await expect(page.getByTestId('security-chart')).toBeVisible();
  await expect(page.getByTestId('security-top-projects')).toBeVisible();

  const read = await posture;
  expect(read.status(), await read.text()).toBe(200);
  const card = page.getByTestId('security-posture-card');
  await expect(card).toBeVisible();
  // The stack always reports the modalities it does not inspect (the route
  // states `uninspected_modalities` in every answer).
  await expect(card.locator('[data-reason="uninspected_modalities"]')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('security-posture-error')).toHaveCount(0);
  await expect(page.getByTestId('admin-item-denied')).toHaveCount(0);
});

test('the Signals tab opens on the list route and shows a seeded signal', async ({ page }) => {
  const seeded = await seededSignalId(page.request);
  const listed = page.waitForResponse(
    (r) => new URL(r.url()).pathname.endsWith('/api/v2/console/security_signals') && r.request().method() === 'GET',
  );
  await page.goto(`${BASE_URL}/console/security/signals`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('admin-security-signals-tab-signals').click();
  await expect(page).toHaveURL(/\/console\/app\/security\/signals\/list$/);
  await expect(page.getByTestId('admin-security-signals-tab-signals')).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByTestId('admin-nav-item-security-signals')).toHaveAttribute('aria-current', 'page');

  const read = await listed;
  expect(read.status(), await read.text()).toBe(200);
  const body = (await read.json()) as { readonly signals: readonly unknown[] };
  expect(body.signals.length, 'the real list route answers the seeded rows').toBeGreaterThan(0);
  await expect(page.getByTestId('security-signals-table')).toBeVisible({ timeout: 20_000 });
  await expect(page.getByTestId('security-signals-error')).toHaveCount(0);

  // Narrowed to the seeded type, the seeded row is on the first page,
  // whatever the journeys before this one recorded.
  const narrowed = page.waitForResponse(
    (r) => r.url().includes('/api/v2/console/security_signals?') && r.url().includes(`type=${SEEDED_SIGNAL_TYPE}`),
  );
  await page.getByTestId('security-signals-type').fill(SEEDED_SIGNAL_TYPE);
  expect((await narrowed).status()).toBe(200);
  await expect(page.getByTestId(`security-signal-row-${seeded}`)).toBeVisible({ timeout: 20_000 });
});

test('a seeded signal opens in the detail drawer', async ({ page }) => {
  const seeded = await seededSignalId(page.request);
  await page.goto(`${BASE_URL}/console/security/signals/list`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('security-signals-type').fill(SEEDED_SIGNAL_TYPE);
  const row = page.getByTestId(`security-signal-row-${seeded}`);
  await expect(row).toBeVisible({ timeout: 20_000 });
  const detail = page.waitForResponse(
    (r) => new URL(r.url()).pathname.endsWith(`/api/v2/console/security_signals/${seeded}`) && r.request().method() === 'GET',
  );
  await row.click();

  expect((await detail).status()).toBe(200);
  const drawer = page.getByTestId('security-signal-drawer');
  await expect(drawer).toHaveAttribute('data-signal-id', seeded);
  await expect(page).toHaveURL(new RegExp(`signal=${seeded}`));
  await expect(page.getByTestId('security-signals-error')).toHaveCount(0);
});

test('a derived signal opens from its address with its contributing signals', async ({ page }) => {
  // No derived signal is seeded (no rule fires on the stack): the detail is
  // served from the `v2.yaml` example over the real console.
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signals/${SECURITY_SIGNAL_DETAIL_EXAMPLE.signal_id}`),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_DETAIL_EXAMPLE }),
  );
  await page.goto(`${BASE_URL}/console/security/signals/${SECURITY_SIGNAL_DETAIL_EXAMPLE.signal_id}`, {
    waitUntil: 'domcontentloaded',
  });
  await expect(page.getByTestId('security-signal-contributing')).toBeVisible({ timeout: 20_000 });
});

/*
 * E5.4b (issue 2669): the evidence link. The administrator reads evidence in
 * the signal's project, so one click on the link lists the run's steps and
 * opens the referenced step through the project routes. The seeded signals
 * reference no run step, so the detail, the caller's own project
 * permissions and the run's steps are served from the `v2.yaml` shapes.
 */
const STEP = '0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c';
const EVIDENCE_SIGNAL = {
  ...SECURITY_SIGNAL_DETAIL_EXAMPLE,
  derived: false,
  contributing_signal_ids: [],
  correlation: { ...SECURITY_SIGNAL_DETAIL_EXAMPLE.correlation, execution_id: 'exec-1' },
  signal: {
    ...SECURITY_SIGNAL_DETAIL_EXAMPLE.signal,
    locator: { step_ref: `${STEP}:inputs` },
    evidence: { ref: 'cmVmZXJlbmNl.c2lnbmF0dXJl' },
  },
};

test('the evidence link reaches the run step list in one click', async ({ page }) => {
  const project = EVIDENCE_SIGNAL.project_id;
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signals/${EVIDENCE_SIGNAL.signal_id}`),
    (route) => route.fulfill({ json: EVIDENCE_SIGNAL }),
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/auth/permissions/prompt_lib/${project}`),
    (route) => route.fulfill({ json: [{ name: 'runs.evidence.read', enabled: true }] }),
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/elitea_core/run_steps/prompt_lib/${project}/exec-1`),
    (route) =>
      route.fulfill({
        json: {
          run: {},
          next_after_seq: null,
          steps: [
            {
              seq: 1, step_id: STEP, kind: 'tool_call', name: 'search',
              inputs: { status: 'stored', digest: '9f86d081884c7d659a2f', size: 21, original_size: 21, truncated: false, filtered: false, media_type: 'application/json' },
              outputs: { status: 'empty', digest: null, size: 0, original_size: 0, truncated: false, filtered: false, media_type: 'application/json' },
            },
          ],
        },
      }),
  );
  const resolved = page.waitForRequest(
    (r) => r.url().endsWith(`/api/v2/elitea_core/evidence_references/prompt_lib/${project}/resolve`) && r.method() === 'POST',
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/elitea_core/evidence_references/prompt_lib/${project}/resolve`),
    (route) =>
      route.fulfill({
        json: {
          signal_event_id: EVIDENCE_SIGNAL.signal_id, run_id: 'exec-1', step_id: STEP, side: 'inputs', status: 'stored',
          digest: '9f86d081884c7d659a2f', media_type: 'application/json', truncated: false, filtered: false,
          encoding: 'utf-8', content: '{"tool_result":"..."}', expired_at: null, policy: null,
        },
      }),
  );
  await page.goto(`${BASE_URL}/console/security/signals/${EVIDENCE_SIGNAL.signal_id}`, { waitUntil: 'domcontentloaded' });
  const drawer = page.getByTestId('security-signal-drawer');
  await expect(drawer.getByTestId('security-signal-steps')).toBeVisible({ timeout: 20_000 });
  await expect(drawer.getByTestId('security-signal-step-1')).toHaveAttribute('data-referenced', 'true');
  await drawer.getByTestId('security-signal-evidence-open').click();
  const request = await resolved;
  // The reference goes in the body, never in the address.
  expect(new URL(request.url()).search).toBe('');
  expect(request.postDataJSON()).toEqual({ reference: EVIDENCE_SIGNAL.signal.evidence.ref });
  await expect(drawer.getByTestId('security-signal-evidence-content')).toHaveAttribute('data-step-id', STEP);
});

/*
 * E5.5b (issue 2670): marking a signal a false positive. The administrator
 * confirms with a reason; the action route is called, the overview's open
 * count drops by the signal and the list shows its state. The ledger is
 * served (see above) and answers as the server does after the review.
 */
test('marking a signal a false positive removes it from the overview count and shows the state in the list', async ({ page }) => {
  const first = SECURITY_SIGNAL_LIST_EXAMPLE.signals[0];
  if (!first) throw new Error('the signal list example has no signal');
  let marked = false;
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals'),
    (route) =>
      route.fulfill({
        json: {
          ...SECURITY_SIGNAL_LIST_EXAMPLE,
          signals: SECURITY_SIGNAL_LIST_EXAMPLE.signals.map((s) => (s.signal_id === first.signal_id && marked ? { ...s, triage_state: 'false_positive' } : s)),
        },
      }),
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signals/${first.signal_id}`),
    (route) =>
      route.fulfill({
        json: { ...SECURITY_SIGNAL_DETAIL_EXAMPLE, ...first, contributing_signal_ids: [], triage_state: marked ? 'false_positive' : first.triage_state },
      }),
  );
  // The overview's counts as the server answers them: the signal is one of
  // the open high-severity signals until its review, and leaves them after.
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals/aggregates'),
    (route) =>
      route.fulfill({
        json: { ...SECURITY_SIGNAL_AGGREGATES_EXAMPLE, open_high_severity: SECURITY_SIGNAL_AGGREGATES_EXAMPLE.open_high_severity - (marked ? 1 : 0) },
      }),
  );
  const acted = page.waitForRequest(
    (r) => r.url().endsWith(`/api/v2/console/security_signals/${first.signal_id}/actions/false_positive`) && r.method() === 'POST',
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signals/${first.signal_id}/actions/false_positive`),
    (route) => {
      marked = true;
      return route.fulfill({
        json: {
          signal_id: first.signal_id, state: 'false_positive', reason_code: 'test_traffic', note: null,
          action: 'false_positive', suspension_id: null, response_id: null, created_at: new Date().toISOString(),
        },
      });
    },
  );

  const before = SECURITY_SIGNAL_AGGREGATES_EXAMPLE.open_high_severity;
  await page.goto(`${BASE_URL}/console/security/signals`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('security-count-open-high')).toHaveAttribute('data-count', String(before), { timeout: 20_000 });
  await page.getByTestId('admin-security-signals-tab-signals').click();
  await page.getByTestId(`security-signal-row-${first.signal_id}`).click({ timeout: 20_000 });
  const drawer = page.getByTestId('security-signal-drawer');
  await drawer.getByTestId('security-signal-action-false_positive').click();
  const dialog = page.getByTestId('security-signal-action-dialog');
  await openMuiSelect(dialog.getByRole('combobox'));
  await page.getByRole('option', { name: 'Test traffic' }).click();
  await dialog.getByRole('button', { name: 'Mark as false positive' }).click();
  expect((await acted).postDataJSON()).toEqual({ reason_code: 'test_traffic' });
  // The dialog closes once the action is recorded; the drawer stays open on
  // the signal's new state, and the person closes it to go on.
  await expect(dialog).toBeHidden();
  await expect(drawer.getByTestId('security-signal-triage-state')).toHaveAttribute('data-state', 'false_positive', { timeout: 20_000 });
  await page.getByRole('dialog', { name: 'Security signal' }).getByRole('button', { name: 'Close' }).click();
  await expect(drawer).toBeHidden();
  await expect(page.getByTestId(`security-signal-row-${first.signal_id}`).getByTestId('security-signal-triage-chip')).toHaveAttribute(
    'data-state',
    'false_positive',
  );
  await page.getByTestId('admin-security-signals-tab-overview').click();
  await expect(page.getByTestId('security-count-open-high')).toHaveAttribute('data-count', String(before - 1), { timeout: 20_000 });
});

/** The rule the Rules journey turns off and back on: on its defaults on a fresh stack. */
const TUNED_RULE = 'derived.egress_probe';

test('an administrator turns a rule off on the Rules tab and the change shows in the Audit Trail', async ({ page }) => {
  const listed = page.waitForResponse(
    (r) => new URL(r.url()).pathname.endsWith('/api/v2/console/security_signal_rules') && r.request().method() === 'GET',
  );
  await page.goto(`${BASE_URL}/console/security/signals`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('admin-security-signals-tab-rules').click();
  await expect(page).toHaveURL(/\/console\/app\/security\/signals\/rules$/);
  const read = await listed;
  expect(read.status(), await read.text()).toBe(200);
  await expect(page.getByTestId('security-rules')).toHaveAttribute('data-writable', 'true');

  const row = page.getByTestId(`security-rule-row-${TUNED_RULE}`);
  await expect(row).toBeVisible({ timeout: 20_000 });
  await row.click();
  const drawer = page.getByTestId('security-rule-drawer');
  await expect(drawer).toHaveAttribute('data-rule-id', TUNED_RULE);
  const enabled = drawer.getByTestId('security-rule-enabled');
  // A rerun of a journey that stopped half-way finds the rule off: reset it first.
  if (!(await enabled.isChecked())) {
    const reset = page.waitForResponse((r) => r.url().includes(`/security_signal_rules/${TUNED_RULE}/reset`));
    await drawer.getByTestId('security-rule-reset').click();
    expect((await reset).status()).toBe(200);
    await expect(enabled).toBeChecked({ timeout: 10_000 });
  }
  await enabled.click();
  await expect(drawer.getByTestId('security-rule-weakening').locator('[data-kind="rule_disabled"]')).toBeVisible();
  const changedAt = Date.now() - 60_000;
  const [saved] = await Promise.all([
    page.waitForResponse((r) => r.url().includes(`/security_signal_rules/${TUNED_RULE}`) && r.request().method() === 'PUT'),
    drawer.getByTestId('security-rule-save').click(),
  ]);
  expect(saved.status(), await saved.text()).toBe(200);
  expect(((await saved.json()) as { effective: { enabled: boolean } }).effective.enabled).toBe(false);
  await expect(row.getByTestId('security-rule-state')).toHaveAttribute('data-enabled', 'false');

  // The recorder writes within a quarter second; reload until the row is in.
  await expect(async () => {
    const listing = page.waitForResponse((r) => r.url().includes('/elitea_core/audit_traces/console'));
    await page.goto(`${BASE_URL}/console/audit`, { waitUntil: 'domcontentloaded' });
    const body = (await (await listing).json()) as { rows?: { root_action?: string; start_time?: string }[] };
    const fresh = (body.rows ?? []).filter(
      (entry) => entry.root_action === 'security_signal_rule.updated' && new Date(String(entry.start_time)).getTime() >= changedAt,
    );
    expect(fresh.length, 'the Audit Trail carries the rule change').toBeGreaterThan(0);
  }).toPass({ timeout: 20_000 });
  await expect(page.getByTestId('audit-trace-row').filter({ hasText: 'security_signal_rule.updated' }).first()).toBeVisible();

  // Leave the rule as seeded: Reset to default from its drawer.
  await page.goto(`${BASE_URL}/console/security/signals/rules`, { waitUntil: 'domcontentloaded' });
  await page.getByTestId(`security-rule-row-${TUNED_RULE}`).click({ timeout: 20_000 });
  const [restored] = await Promise.all([
    page.waitForResponse((r) => r.url().includes(`/security_signal_rules/${TUNED_RULE}/reset`)),
    page.getByTestId('security-rule-drawer').getByTestId('security-rule-reset').click(),
  ]);
  expect(restored.status(), await restored.text()).toBe(200);
});

test('an administrator throttles a person from a signal, sees it active and ends it', async ({ page }) => {
  const first = SECURITY_SIGNAL_LIST_EXAMPLE.signals[0];
  if (!first) throw new Error('the signal list example has no signal');
  const subject = { type: 'user', id: '3b7c9e2a-1d4f-4a6b-8c0e-2f5a7d9b1c3e', role: 'subject' };
  const [example] = SECURITY_RESPONSES_EXAMPLE.responses;
  if (!example) throw new Error('the responses example has no response');
  // The served response: none until the throttle, then the one it started.
  let throttle: Record<string, unknown> | null = null;
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals'),
    (route) => route.fulfill({ json: SECURITY_SIGNAL_LIST_EXAMPLE }),
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signals/${first.signal_id}`),
    (route) => route.fulfill({ json: { ...SECURITY_SIGNAL_DETAIL_EXAMPLE, ...first, actor: subject, contributing_signal_ids: [] } }),
  );
  const acted = page.waitForRequest(
    (r) => r.url().endsWith(`/api/v2/console/security_signals/${first.signal_id}/actions/throttle_user`) && r.method() === 'POST',
  );
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signals/${first.signal_id}/actions/throttle_user`),
    (route) => {
      const now = Date.now();
      throttle = {
        ...example, cause: 'manual', rule_id: undefined, signal_id: first.signal_id, subject: subject.id,
        started_at: new Date(now).toISOString(), expires_at: new Date(now + 4 * 3_600_000).toISOString(),
      };
      return route.fulfill({
        json: {
          signal_id: first.signal_id, state: 'acknowledged', reason_code: 'confirmed_abuse', note: null,
          action: 'throttle_user', suspension_id: null, response_id: example.id, created_at: new Date(now).toISOString(),
        },
      });
    },
  );
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signal_responses'),
    (route) => route.fulfill({ json: { responses: throttle === null ? [] : [throttle] } }),
  );
  const ended = page.waitForRequest((r) => r.url().endsWith(`/api/v2/console/security_signal_responses/${example.id}:end`) && r.method() === 'POST');
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signal_responses/${example.id}:end`),
    (route) => {
      const now = new Date().toISOString();
      throttle = throttle === null ? null : { ...throttle, state: 'ended', ended_at: now, ended_by: 'operator' };
      return route.fulfill({ json: throttle });
    },
  );

  // The console document is the real server's, never routed: the button's
  // gate reads the two actions the throttle needs from it.
  const consoleRead = page.waitForResponse(
    (r) => new URL(r.url()).pathname.endsWith('/api/v2/console/capabilities') && r.request().method() === 'GET',
  );
  await page.goto(`${BASE_URL}/console/security/signals/list`, { waitUntil: 'domcontentloaded' });
  const consoleDocument = (await (await consoleRead).json()) as { actions?: unknown };
  expect(consoleDocument.actions).toEqual(expect.arrayContaining(['security_signals_review', 'llm_policy_manage']));
  await page.getByTestId(`security-signal-row-${first.signal_id}`).click({ timeout: 20_000 });
  const drawer = page.getByTestId('security-signal-drawer');
  const button = drawer.getByTestId('security-signal-action-throttle-user');
  await expect(button).toBeEnabled({ timeout: 20_000 });
  await button.click();
  const dialog = page.getByTestId('security-signal-throttle-dialog');
  await openMuiSelect(dialog.getByRole('combobox').first());
  await page.getByRole('option', { name: 'Confirmed abuse', exact: true }).click();
  await openMuiSelect(dialog.getByRole('combobox').nth(1));
  // Exact: '4 h' is also the end of '24 h'.
  await page.getByRole('option', { name: '4 h', exact: true }).click();
  await dialog.getByRole('button', { name: 'Throttle user' }).click();
  expect((await acted).postDataJSON()).toEqual({ reason_code: 'confirmed_abuse', duration_seconds: 14400, requests_per_min: 5 });
  await expect(drawer.getByTestId('security-signal-throttle-done')).toBeVisible();
  await page.getByRole('dialog', { name: 'Security signal' }).getByRole('button', { name: 'Close' }).click();

  await page.getByTestId('admin-security-signals-tab-responses').click();
  await expect(page).toHaveURL(/\/console\/app\/security\/signals\/responses$/);
  const row = page.getByTestId(`security-response-row-${example.id}`);
  await expect(row.getByTestId('security-response-state')).toHaveAttribute('data-state', 'active', { timeout: 20_000 });
  await row.getByTestId(`security-response-end-${example.id}`).click();
  await ended;
  await expect(row.getByTestId('security-response-state')).toHaveAttribute('data-state', 'ended', { timeout: 20_000 });
  await expect(row.getByTestId(`security-response-end-${example.id}`)).toHaveCount(0);
});

/*
 * E7.3 (issue 2431): Resolve a pseudonym with a stated reason. No built-in
 * role holds security.signals.reidentify, so the administrator's own console
 * document has no Resolve; served with the action added (as a custom role
 * would give it), the drawer resolves the actor with a reason, sends it in
 * the body, and shows the person in the drawer only.
 */
test('resolving a pseudonym needs the action and a reason, and shows the person in the drawer', async ({ page }) => {
  const first = SECURITY_SIGNAL_LIST_EXAMPLE.signals[0];
  if (!first) throw new Error('the signal list example has no signal');
  const detail = { ...SECURITY_SIGNAL_DETAIL_EXAMPLE, ...first, contributing_signal_ids: [] };
  await page.route(
    (url) => url.pathname.endsWith(`/api/v2/console/security_signals/${first.signal_id}`),
    (route) => route.fulfill({ json: detail }),
  );
  await page.goto(`${BASE_URL}/console/security/signals/${first.signal_id}`, { waitUntil: 'domcontentloaded' });
  const drawer = page.getByTestId('security-signal-drawer');
  await expect(drawer.getByTestId('security-signal-actor-id')).toBeVisible({ timeout: 20_000 });
  await expect(drawer.getByTestId('security-signal-reidentify')).toHaveCount(0);

  let granted = false;
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/capabilities'),
    async (route) => {
      const response = await route.fetch();
      const document = (await response.json()) as { actions?: string[] };
      granted = true;
      await route.fulfill({ response, json: { ...document, actions: [...(document.actions ?? []), 'security_signals_reidentify'] } });
    },
  );
  const resolved = page.waitForRequest(
    (r) => r.url().endsWith('/api/v2/console/security_signals/console/reidentify') && r.method() === 'POST',
  );
  await page.route(
    (url) => url.pathname.endsWith('/api/v2/console/security_signals/console/reidentify'),
    (route) =>
      route.fulfill({
        headers: { 'Cache-Control': 'no-store' },
        json: { signal_id: first.signal_id, role: 'actor', outcome: 'resolved', person: { user_id: testGuid(42), display_name: 'Ada Lovelace', email: 'ada@example.com' } },
      }),
  );
  await page.reload({ waitUntil: 'domcontentloaded' });
  await drawer.getByTestId('security-signal-reidentify-actor').click({ timeout: 20_000 });
  expect(granted).toBe(true);
  const dialog = page.getByTestId('security-signal-reidentify-dialog');
  await expect(dialog.getByRole('button', { name: 'Resolve' })).toBeDisabled();
  await openMuiSelect(dialog.getByRole('combobox'));
  await page.getByRole('option', { name: 'Incident investigation' }).click();
  await dialog.getByRole('button', { name: 'Resolve' }).click();
  const request = await resolved;
  expect(new URL(request.url()).search).toBe('');
  expect(request.postDataJSON()).toEqual({ signal_id: first.signal_id, role: 'actor', reason_code: 'incident_investigation' });
  await expect(drawer.getByTestId('security-signal-reidentify-answer')).toContainText('ada@example.com');
  await expect(page).not.toHaveURL(/ada/);
});
