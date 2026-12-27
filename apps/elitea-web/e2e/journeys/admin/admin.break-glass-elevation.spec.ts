/**
 * Journey: a break-glass elevation from the request to its end, at the API
 * level (ADR-0059 decision 5, "Path 1"; issue 2597).
 *
 * The emergency persona (`emergency_access`: `access.breakglass.request` and
 * nothing else) asks in a session of its own, the platform-admin persona
 * approves (an `admin` level), and the start first answers `401
 * reauthentication_required` for a sign-in older than the window. The
 * persona then signs in again against the OIDC mock with `max_age`, which
 * renews the SAME session in place, so the start succeeds in the session
 * that asked. Under the elevation the persona reads an administration route
 * that its standing role does not open; after the end it is refused again.
 *
 * The window is lowered to one minute for the journey (the `break_glass`
 * section's `reauthentication_minutes`, by the global-admin persona) and put
 * back after it, so the 401 is the server's own answer to a sign-in that is
 * older than the window, not a mocked one. The journey therefore waits just
 * over a minute between the first sign-in and the first start.
 *
 * Serial across engines through a named lock: one person has one open
 * request at a time, so two engines driving the same persona would refuse
 * each other with `409 elevation_request_pending`, and the window is shared
 * state.
 */
import { test, expect, request as playwrightRequest, type APIRequestContext, type Page } from '@playwright/test';

import { ADMIN_PERSONAS } from '../../fixtures/adminPersonas';
import { API_BASE } from '../../fixtures/api';
import { API_REASON_HEADERS } from '../../fixtures/dangerousAction';
import { acquireNamedLock } from '../../fixtures/mutex';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

const SECTION_URL = `${API_BASE}/console/plugin_config_values/console/break_glass`;
const WINDOW_MINUTES = 1;
const OIDC_HOST = new RegExp(`oidc\\.localhost:${process.env['E2E_OIDC_PORT'] ?? '9400'}`);
const EMERGENCY = ADMIN_PERSONAS.find((persona) => persona.role === 'emergency_access')!;

/** The administration route the elevation opens: the history needs access.roles.view. */
const ELEVATED_ROUTE = `${API_BASE}/console/access/elevations?limit=1`;

interface ElevationView {
  id: string;
  state: string;
  level: string | null;
  expires_at: string | null;
  end_reason: string | null;
}

/**
 * Settles a request a failed run left open, as the approver: a waiting one is
 * denied and an active one ended, so the persona's next request is not
 * refused with `409 elevation_request_pending`. Best effort: an approved,
 * unstarted request cannot be withdrawn and runs out with its lifetime.
 */
async function settle(approver: APIRequestContext, request: { id: string; state: string } | null): Promise<void> {
  if (request?.state === 'requested') {
    await approver.post(`${API_BASE}/console/access/elevations/${request.id}/deny`, {
      data: { reason_code: 'standing_access_suffices' },
    });
  } else if (request?.state === 'active') {
    await approver.post(`${API_BASE}/console/access/elevations/${request.id}/end`);
  }
}

/** One OIDC round trip against the mock: `/auth/oidc/login` with `query`. */
async function signIn(page: Page, query: string): Promise<void> {
  await page.goto(`${BASE_URL}/auth/oidc/login${query}`, { waitUntil: 'domcontentloaded' });
  await page.waitForURL(OIDC_HOST, { timeout: 15_000 });
  await page.getByLabel('Subject').fill(EMERGENCY.email);
  await page.getByRole('button', { name: 'Authorize', exact: true }).click();
  await page.waitForURL(`${BASE_URL}/**`, { timeout: 15_000 });
}

test('an elevation is requested, approved, re-authenticated for, started, used and ended', async ({ browser }) => {
  test.setTimeout(240_000);
  const release = await acquireNamedLock('break-glass-emergency-persona');
  const context = await browser.newContext();
  const approver = await playwrightRequest.newContext({
    baseURL: BASE_URL,
    storageState: STORAGE_STATE.personas.admin,
  });
  const owner = await playwrightRequest.newContext({
    baseURL: BASE_URL,
    storageState: STORAGE_STATE.personas.super_admin,
  });
  let restore: number | undefined;
  let open: { id: string; state: string } | null = null;
  try {
    const section = await owner.get(SECTION_URL);
    expect(section.status(), await section.text()).toBe(200);
    const values = ((await section.json()) as { values?: Record<string, unknown> }).values ?? {};
    restore = typeof values['reauthentication_minutes'] === 'number' ? values['reauthentication_minutes'] : 15;
    const lowered = await owner.put(SECTION_URL, {
      headers: API_REASON_HEADERS,
      data: { values: { reauthentication_minutes: WINDOW_MINUTES } },
    });
    expect(lowered.status(), await lowered.text()).toBe(200);

    const page = await context.newPage();
    await signIn(page, '');
    const signedInAt = Date.now();
    const requester = page.request;

    // A request an earlier failed run left open is settled first.
    const mine = await requester.get(`${API_BASE}/console/access/elevations/mine`);
    expect(mine.status(), await mine.text()).toBe(200);
    await settle(approver, ((await mine.json()) as { request: ElevationView | null }).request);

    // Before the elevation the persona's standing role does not open the route.
    expect((await requester.get(ELEVATED_ROUTE)).status()).toBe(403);

    const asked = await requester.post(`${API_BASE}/console/access/elevations`, {
      data: { reason_code: 'incident', reason: 'E2E break-glass journey', ticket: 'E2E-2597', duration_minutes: 15 },
    });
    expect(asked.status(), await asked.text()).toBe(201);
    const id = ((await asked.json()) as ElevationView).id;
    open = { id, state: 'requested' };

    const approved = await approver.post(`${API_BASE}/console/access/elevations/${id}/approve`);
    expect(approved.status(), await approved.text()).toBe(200);
    expect(((await approved.json()) as ElevationView).level).toBe('admin');
    open = { id, state: 'approved' };

    // The sign-in grows older than the window: the start asks for a new one.
    await page.waitForTimeout(Math.max(0, signedInAt + WINDOW_MINUTES * 60_000 + 5_000 - Date.now()));
    const refused = await requester.post(`${API_BASE}/console/access/elevations/${id}/start`);
    expect(refused.status(), await refused.text()).toBe(401);
    expect(await refused.text()).toContain('reauthentication_required');
    expect(refused.headers()['x-elitea-reauthentication-method']).toBe('oidc');
    const maxAge = refused.headers()['x-elitea-reauthentication-max-age'];
    expect(maxAge).toBe(String(WINDOW_MINUTES * 60));

    // Re-authenticate against the OIDC mock: the limited sign-in renews the
    // session in place, so the request made in it stays startable.
    const cookieOf = async (): Promise<string | undefined> =>
      (await context.cookies()).find((cookie) => cookie.name === 'elitea_session')?.value;
    const before = await cookieOf();
    await signIn(page, `?max_age=${maxAge}&target_to=${encodeURIComponent('/console/')}`);
    expect(await cookieOf(), 'the session cookie is replaced by the re-authentication').not.toBe(before);

    const started = await requester.post(`${API_BASE}/console/access/elevations/${id}/start`);
    expect(started.status(), await started.text()).toBe(200);
    const active = (await started.json()) as ElevationView;
    expect(active.state).toBe('active');
    expect(active.expires_at).not.toBeNull();
    open = { id, state: 'active' };

    // Under the elevation the route opens.
    const elevated = await requester.get(ELEVATED_ROUTE);
    expect(elevated.status(), await elevated.text()).toBe(200);

    // The holder ends it; the next request holds no elevated permission.
    const ended = await requester.post(`${API_BASE}/console/access/elevations/${id}/end`);
    expect(ended.status(), await ended.text()).toBe(200);
    expect(((await ended.json()) as ElevationView).end_reason).toBe('holder');
    open = null;
    expect((await requester.get(ELEVATED_ROUTE)).status()).toBe(403);
  } finally {
    await settle(approver, open).catch(() => undefined);
    if (restore !== undefined) {
      await owner.put(SECTION_URL, {
        headers: API_REASON_HEADERS,
        data: { values: { reauthentication_minutes: restore } },
      });
    }
    await owner.dispose();
    await approver.dispose();
    await context.close();
    await release();
  }
});
