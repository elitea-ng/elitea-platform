/**
 * Journey: a SAML re-authentication renews the session before a break-glass
 * start (ADR-0059 decision 5, "Path 1" step 4; issues 3178 and 3459).
 *
 * The person is `E2E_SAML_PERSON` (`e2e-saml-emergency-<epoch>@autotest.local`), who holds
 * `emergency_access` and nothing else. `scripts/e2e-stack.sh saml` seeds
 * the person and the role before the run (a SAML person of its own: the
 * seeded emergency persona is linked to the OIDC plane, and a SAML assertion
 * of its address is refused as cross-protocol adoption). The platform
 * administrator persona approves.
 *
 * 1. The person signs in through the SAML IdP mock. An ordinary SAML
 *    sign-in proves no authentication time (no ForceAuthn), so the session
 *    is never "recent": the start is the server's own
 *    `401 reauthentication_required` with
 *    `X-Elitea-Reauthentication-Method: saml`, no window to wait out.
 * 2. Request, approval by a second person, the 401.
 * 3. The limited sign-in: `/auth/saml/login?max_age=…` sends a ForceAuthn
 *    AuthnRequest and binds the session. The IdP's POST to the ACS is
 *    cross-site, so the browser withholds the Lax session cookie; the ACS
 *    answers the same-site hop page, which posts the response once more
 *    from this origin, with the cookie. The step-up renews the session in
 *    place: a new cookie value, the same session row and reference.
 * 4. The start succeeds in the same session, the route the elevation opens
 *    answers, and the person ends it.
 *
 * The network log proves the hop: exactly two ACS POSTs, the IdP's
 * (cross-site) and the hop page's (this origin), and the hop page once.
 * The verb then checks in the database that the person has exactly one
 * session row and that the started elevation is bound to it.
 */
import { test, expect, request as playwrightRequest, type APIRequestContext, type Page } from '@playwright/test';

import { API_BASE } from '../../../fixtures/api';
import { readSamlIdpStatus, registerSamlProvider, SAML_IDP_ORIGIN } from '../../../fixtures/samlProvider';
import { BASE_URL, STORAGE_STATE } from '../../../../playwright.config';

/** Seeded by `scripts/e2e-stack.sh saml` with `emergency_access`, new each run. */
const PERSON = process.env['E2E_SAML_PERSON'] ?? 'e2e-saml-emergency@autotest.local';

/** The administration route the elevation opens: the history needs access.roles.view. */
const ELEVATED_ROUTE = `${API_BASE}/console/access/elevations?limit=1`;

interface ElevationView {
  id: string;
  state: string;
  level: string | null;
  expires_at: string | null;
  end_reason: string | null;
}

/** One ACS POST as the browser sent it. */
interface AcsPost {
  /** The origin of the page that posted it. */
  origin: string;
  hop: boolean;
}

/**
 * Settles a request a failed run left open, as the approver, so the next
 * request is not refused with `409 elevation_request_pending`.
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

/** A SAML sign-in that lands on `target`; `limit` is the `max_age` of a limited one. */
async function signInWithSaml(page: Page, target: string, limit?: string): Promise<void> {
  const query = new URLSearchParams({ login_hint: PERSON, target_to: target });
  if (limit !== undefined) query.set('max_age', limit);
  await page.goto(`${BASE_URL}/auth/saml/login?${query.toString()}`, { waitUntil: 'domcontentloaded' });
  await page.waitForURL(`${BASE_URL}${target}**`, { timeout: 20_000 });
}

test('a SAML re-authentication renews the session, and the elevation starts in it', async ({ browser }) => {
  test.setTimeout(120_000);
  const provider = await registerSamlProvider();
  const context = await browser.newContext({ storageState: { cookies: [], origins: [] } });
  const approver = await playwrightRequest.newContext({
    baseURL: BASE_URL,
    storageState: STORAGE_STATE.personas.admin,
  });
  let open: { id: string; state: string } | null = null;
  try {
    const page = await context.newPage();
    const acsPosts: AcsPost[] = [];
    const hopPages: string[] = [];
    page.on('request', (request) => {
      if (request.method() !== 'POST' || new URL(request.url()).pathname !== '/auth/saml/acs') return;
      // The page that posted: the frame has not committed the ACS answer yet.
      // Not the Origin header, which the hop page's no-referrer policy turns
      // into `null`.
      acsPosts.push({
        origin: new URL(request.frame().url()).origin,
        hop: (request.postData() ?? '').includes('elitea_same_site='),
      });
    });
    page.on('response', async (response) => {
      const request = response.request();
      if (request.method() !== 'POST' || new URL(response.url()).pathname !== '/auth/saml/acs') return;
      if (response.status() === 200 && (response.headers()['content-type'] ?? '').startsWith('text/html')) {
        hopPages.push(response.url());
      }
    });

    // 1. The ordinary sign-in.
    await signInWithSaml(page, '/console/');
    const requester = page.request;
    const info = await requester.get(`${BASE_URL}/auth/info`);
    expect(await info.json()).toMatchObject({ authenticated: true, email: PERSON });
    expect(acsPosts, 'an ordinary sign-in posts to the ACS once and does not hop').toEqual([
      { origin: SAML_IDP_ORIGIN, hop: false },
    ]);

    const mine = await requester.get(`${API_BASE}/console/access/elevations/mine`);
    expect(mine.status(), await mine.text()).toBe(200);
    await settle(approver, ((await mine.json()) as { request: ElevationView | null }).request);
    expect((await requester.get(ELEVATED_ROUTE)).status(), 'the standing role does not open the route').toBe(403);

    // 2. Request, approval by a second person, and the server's 401.
    const asked = await requester.post(`${API_BASE}/console/access/elevations`, {
      data: {
        reason_code: 'incident',
        reason: 'E2E SAML break-glass journey',
        ticket: 'E2E-3459',
        duration_minutes: 15,
      },
    });
    expect(asked.status(), await asked.text()).toBe(201);
    const id = ((await asked.json()) as ElevationView).id;
    open = { id, state: 'requested' };

    const approved = await approver.post(`${API_BASE}/console/access/elevations/${id}/approve`);
    expect(approved.status(), await approved.text()).toBe(200);
    open = { id, state: 'approved' };

    const refused = await requester.post(`${API_BASE}/console/access/elevations/${id}/start`);
    expect(refused.status(), await refused.text()).toBe(401);
    expect(await refused.text()).toContain('reauthentication_required');
    expect(refused.headers()['x-elitea-reauthentication-method']).toBe('saml');
    const maxAge = refused.headers()['x-elitea-reauthentication-max-age'];
    expect(maxAge, 'the refusal states the window in seconds').toMatch(/^[1-9][0-9]*$/);

    // 3. The limited SAML sign-in: ForceAuthn, the cross-site ACS POST, the
    // hop page, the same-site POST with the session cookie.
    const cookieOf = async (): Promise<string | undefined> =>
      (await context.cookies(BASE_URL)).find((cookie) => cookie.name === 'elitea_session')?.value;
    const before = await cookieOf();
    expect(before, 'the ordinary sign-in left a session cookie').toBeTruthy();
    const forcedBefore = (await readSamlIdpStatus(requester)).force_authn_requests;
    acsPosts.length = 0;
    hopPages.length = 0;
    await signInWithSaml(page, '/console/', maxAge);
    expect(
      (await readSamlIdpStatus(requester)).force_authn_requests - forcedBefore,
      'the re-authentication forced one',
    ).toBe(1);
    expect(acsPosts, 'the IdP posted cross-site, then the hop page posted once from this origin').toEqual([
      { origin: SAML_IDP_ORIGIN, hop: false },
      { origin: new URL(BASE_URL).origin, hop: true },
    ]);
    expect(hopPages, 'the hop page was reached exactly once').toHaveLength(1);
    const after = await cookieOf();
    expect(after, 'the step-up rotates the cookie value').toBeTruthy();
    expect(after, 'the step-up rotates the cookie value').not.toBe(before);

    // 4. The start succeeds in the session that asked.
    const started = await requester.post(`${API_BASE}/console/access/elevations/${id}/start`);
    expect(started.status(), await started.text()).toBe(200);
    const active = (await started.json()) as ElevationView;
    expect(active.state).toBe('active');
    expect(active.expires_at).not.toBeNull();
    open = { id, state: 'active' };

    const elevated = await requester.get(ELEVATED_ROUTE);
    expect(elevated.status(), await elevated.text()).toBe(200);

    const ended = await requester.post(`${API_BASE}/console/access/elevations/${id}/end`);
    expect(ended.status(), await ended.text()).toBe(200);
    expect(((await ended.json()) as ElevationView).end_reason).toBe('holder');
    open = null;
    expect((await requester.get(ELEVATED_ROUTE)).status()).toBe(403);
  } finally {
    await settle(approver, open).catch(() => undefined);
    await approver.dispose();
    await context.close();
    await provider.remove();
  }
});
