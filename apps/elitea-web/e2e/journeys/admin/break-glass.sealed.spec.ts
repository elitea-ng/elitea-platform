/**
 * The sealed break-glass sign-in with the identity provider DOWN (ADR-0059
 * decision 5, "Path 2: a sealed credential when single sign-on is down";
 * story R2.7c, #2601).
 *
 * The sealed path is only real if it works with the identity provider
 * stopped. So this journey does not run beside the others, and it does not
 * prepare itself: `scripts/e2e-stack.sh sealed-break-glass -- <command>`
 * issues the credential in the Main container (`elitea-main break-glass
 * issue`, the operator path) for a person with no role, sets the break_glass
 * section's sealed duration to 1 minute, STOPS oidc-mock, runs this project
 * (`sealed-break-glass`, playwright.config.ts), checks the database for the
 * `started` event with the path `sealed` and its activation notice rows, and
 * starts oidc-mock again in an EXIT trap. In CI the suite runs in a container
 * with no container runtime, which is why the verb, not an `afterAll`, owns
 * the stop and the restart.
 *
 * What the browser proves, in order:
 *  1. the identity provider does not answer;
 *  2. the page loads with JavaScript disabled and requests no script (read
 *     from the network log, not from a sampler on the page);
 *  3. an unknown credential is refused (401, the same page);
 *  4. the credential signs in: 303 to the console with the `__Host-` cookie,
 *     whose lifetime is the elevation's, 1 minute;
 *  5. one elevated administration route answers 200, and a project content
 *     route answers 401: off the administration surface the sealed cookie is
 *     no credential at all (#2600), so project content is never reached;
 *  6. the console renders with scripts on, and its calls off the surface
 *     (401) never send the browser to the identity provider that is down:
 *     the admin bundle has no re-authentication flow;
 *  7. the session ends at the expiry: the same cookie, sent by hand after
 *     the browser dropped it, is refused from the expiry on, and not before.
 *
 * One test with steps, not a serial file: the credential works once, so the
 * steps cannot be split or retried (`retries: 0` on the project).
 *
 * A second test, with a credential of its own (E2E_SEALED_CREDENTIAL_END),
 * proves "End now" of the console banner in a sealed session: the session
 * ends before its expiry, the person is signed out and sees the notice, and
 * the cookie is refused at once. It runs after the first, which has ended.
 */
import { expect, request, test, type BrowserContext, type Request } from '@playwright/test';

import { DEFAULT_PROJECT_ID } from '../../fixtures/project';

const SIGN_IN = '/auth/break-glass';
const CONSOLE = '/admin/app/';
const SEALED_COOKIE = '__Host-elitea_sealed';
/** On the administration surface: the elevation at the `admin` level reads it. */
const ADMIN_ROUTE = '/api/v2/admin/auth_users/administration?limit=1';
/** Project content of the seeded project 1: off the administration surface. */
const CONTENT_ROUTE = `/api/v2/elitea_core/applications/prompt_lib/${DEFAULT_PROJECT_ID}`;
const OIDC_PORT = process.env['E2E_OIDC_PORT'] ?? '9400';
const OIDC_DISCOVERY = `http://localhost:${OIDC_PORT}/.well-known/openid-configuration`;
/** The break_glass section's sealed duration the verb sets: 1 minute. */
const SEALED_LIFETIME_MS = 60_000;
const CREDENTIAL_SHAPE = /^bg_[0-9a-f]{24}\.[0-9a-f]{64}$/;

function sealedCredential(name: 'E2E_SEALED_CREDENTIAL' | 'E2E_SEALED_CREDENTIAL_END' = 'E2E_SEALED_CREDENTIAL'): string {
  const value = process.env[name] ?? '';
  if (!CREDENTIAL_SHAPE.test(value)) {
    throw new Error(
      `${name} is not a sealed credential. Run this project through ` +
        '`scripts/e2e-stack.sh sealed-break-glass -- npx playwright test --project=sealed-break-glass`, ' +
        'which issues them and stops the identity provider first.',
    );
  }
  return value;
}

/** A credential of the right shape whose selector matches nothing. */
function unknownCredential(): string {
  const hex = (length: number) =>
    Array.from({ length }, () => Math.floor(Math.random() * 16).toString(16)).join('');
  return `bg_${hex(24)}.${hex(64)}`;
}

/** The status an API route answers to a request that carries only `cookie`. */
async function statusWithCookie(baseURL: string, path: string, cookie: string): Promise<number> {
  const api = await request.newContext({ baseURL, extraHTTPHeaders: { Cookie: `${SEALED_COOKIE}=${cookie}` } });
  try {
    return (await api.get(path, { maxRedirects: 0 })).status();
  } finally {
    await api.dispose();
  }
}

async function sealedCookie(context: BrowserContext) {
  return (await context.cookies()).find((cookie) => cookie.name === SEALED_COOKIE);
}

test('a sealed credential signs in while the identity provider is down, and the session ends at its expiry', async ({
  browser,
  baseURL,
}) => {
  test.setTimeout(240_000);
  const credential = sealedCredential();
  const origin = new URL(baseURL ?? '').origin;

  await test.step('the identity provider does not answer', async () => {
    const api = await request.newContext();
    try {
      const answered = await api.get(OIDC_DISCOVERY, { timeout: 5_000 }).then(
        () => true,
        () => false,
      );
      expect(answered, `${OIDC_DISCOVERY} answered: the identity provider is not stopped`).toBe(false);
    } finally {
      await api.dispose();
    }
  });

  const signIn = await browser.newContext({ javaScriptEnabled: false });
  const page = await signIn.newPage();

  await test.step('the page loads with scripts blocked and requests no script', async () => {
    const requested: Request[] = [];
    page.on('request', (req) => requested.push(req));
    const response = await page.goto(SIGN_IN, { waitUntil: 'load' });
    page.removeAllListeners('request');
    expect(response?.status()).toBe(200);
    expect(response?.headers()['content-security-policy'] ?? '').toContain("script-src 'none'");
    const scripts = requested
      .filter((req) => req.resourceType() === 'script' || /\.m?js$/.test(new URL(req.url()).pathname))
      .map((req) => req.url());
    expect(scripts, 'the sealed sign-in page requested a script').toEqual([]);
    const elsewhere = requested.map((req) => req.url()).filter((url) => new URL(url).origin !== origin);
    expect(elsewhere, 'the sealed sign-in page requested another origin').toEqual([]);
    await expect(page.getByRole('heading', { name: 'Break-glass sign-in' })).toBeVisible();
  });

  await test.step('an unknown credential is refused with 401 and the same page', async () => {
    await page.locator('#credential').fill(unknownCredential());
    const refused = page.waitForResponse(
      (res) => new URL(res.url()).pathname === SIGN_IN && res.request().method() === 'POST',
    );
    await page.getByRole('button', { name: 'Sign in' }).click();
    expect((await refused).status()).toBe(401);
    await expect(page.getByRole('alert')).toHaveText('The sign-in was not accepted.');
    expect(await sealedCookie(signIn)).toBeUndefined();
  });

  let cookieValue = '';
  let expiresAtMs = 0;
  await test.step('the credential signs in: 303 to the console with the sealed cookie', async () => {
    await page.locator('#credential').fill(credential);
    await page.locator('#reason').fill('E2E sealed journey: the identity provider is stopped');
    const landing = page.waitForRequest((req) => new URL(req.url()).pathname === CONSOLE);
    const submittedAt = Date.now();
    await page.getByRole('button', { name: 'Sign in' }).click();
    const post = (await landing).redirectedFrom();
    expect(post?.method()).toBe('POST');
    expect(new URL(post?.url() ?? origin).pathname).toBe(SIGN_IN);
    expect((await post?.response())?.status()).toBe(303);

    const cookie = await sealedCookie(signIn);
    expect(cookie, 'the browser did not keep the sealed cookie').toBeDefined();
    expect(cookie).toMatchObject({ httpOnly: true, secure: true, sameSite: 'Strict', path: '/' });
    cookieValue = cookie?.value ?? '';
    expiresAtMs = (cookie?.expires ?? 0) * 1000;
    // The cookie lives as long as the elevation: the section's 1 minute.
    expect(expiresAtMs - submittedAt).toBeGreaterThan(SEALED_LIFETIME_MS - 15_000);
    expect(expiresAtMs - submittedAt).toBeLessThan(SEALED_LIFETIME_MS + 15_000);
  });

  await test.step('an administration route answers 200, project content 401', async () => {
    const base = baseURL ?? origin;
    expect(await statusWithCookie(base, ADMIN_ROUTE, cookieValue)).toBe(200);
    expect(await statusWithCookie(base, CONTENT_ROUTE, cookieValue)).toBe(401);
  });

  await test.step('the console renders and never sends the browser to the identity provider', async () => {
    const consoleContext = await browser.newContext({ storageState: await signIn.storageState() });
    const consolePage = await consoleContext.newPage();
    const providerRequests: string[] = [];
    consolePage.on('request', (req) => {
      const url = new URL(req.url());
      if (url.port === OIDC_PORT || url.pathname.startsWith('/auth/login') || url.pathname.startsWith('/auth/oidc')) {
        providerRequests.push(req.url());
      }
    });
    await consolePage.goto(CONSOLE);
    await expect(consolePage.getByTestId('admin-nav')).toBeVisible({ timeout: 20_000 });
    // Let the console's own calls (some off the surface, so 401) settle.
    await consolePage.waitForLoadState('networkidle');
    expect(new URL(consolePage.url()).pathname.startsWith(CONSOLE)).toBe(true);
    expect(providerRequests, 'the console sent the browser to the identity provider').toEqual([]);
    await consoleContext.close();
  });

  await test.step('the session ends at the expiry, not before', async () => {
    const base = baseURL ?? origin;
    // Ten seconds before the expiry the session still answers.
    const beforeExpiry = expiresAtMs - 10_000 - Date.now();
    if (beforeExpiry > 0) await new Promise((resolve) => setTimeout(resolve, beforeExpiry));
    expect(await statusWithCookie(base, ADMIN_ROUTE, cookieValue)).toBe(200);
    // From the expiry on, the same cookie, sent by hand, is refused: the
    // server ended the session, not only the browser's copy of the cookie.
    await expect
      .poll(() => statusWithCookie(base, ADMIN_ROUTE, cookieValue), { timeout: 45_000, intervals: [2_000] })
      .toBe(401);
    expect(Date.now()).toBeGreaterThanOrEqual(expiresAtMs - 2_000);
  });

  await signIn.close();
});

test('End now in the console ends a sealed session: the person is signed out, and the cookie is refused at once', async ({
  browser,
  baseURL,
}) => {
  test.setTimeout(120_000);
  const credential = sealedCredential('E2E_SEALED_CREDENTIAL_END');
  const origin = new URL(baseURL ?? '').origin;
  const context = await browser.newContext();
  const page = await context.newPage();
  const providerRequests: string[] = [];
  page.on('request', (req) => {
    const url = new URL(req.url());
    if (url.port === OIDC_PORT || url.pathname.startsWith('/auth/login') || url.pathname.startsWith('/auth/oidc')) {
      providerRequests.push(req.url());
    }
  });

  let cookieValue = '';
  let expiresAtMs = 0;
  await test.step('the credential signs in and the console shows the banner', async () => {
    await page.goto(SIGN_IN);
    await page.locator('#credential').fill(credential);
    await page.locator('#reason').fill('E2E sealed journey: End now');
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByTestId('admin-nav')).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('break-glass-banner')).toBeVisible();
    const cookie = await sealedCookie(context);
    expect(cookie, 'the browser did not keep the sealed cookie').toBeDefined();
    cookieValue = cookie?.value ?? '';
    expiresAtMs = (cookie?.expires ?? 0) * 1000;
  });

  await test.step('End now ends the session: 200, the notice, the cookie dropped', async () => {
    const ended = page.waitForResponse(
      (res) => /\/api\/v2\/admin\/access\/elevations\/[^/]+\/end$/.test(new URL(res.url()).pathname) &&
        res.request().method() === 'POST',
    );
    await page.getByTestId('break-glass-banner-end').click();
    expect((await ended).status()).toBe(200);
    await expect(page.getByTestId('break-glass-signed-out')).toBeVisible();
    await expect(page.getByTestId('break-glass-signed-out-link')).toHaveAttribute('href', SIGN_IN);
    await expect(page.getByTestId('admin-nav')).toHaveCount(0);
    expect(await sealedCookie(context), 'the sealed cookie was not cleared').toBeUndefined();
  });

  await test.step('the cookie is refused at once, well before the expiry', async () => {
    expect(Date.now()).toBeLessThan(expiresAtMs - 5_000);
    expect(await statusWithCookie(baseURL ?? origin, ADMIN_ROUTE, cookieValue)).toBe(401);
    expect(providerRequests, 'the console sent the browser to the identity provider').toEqual([]);
  });

  await context.close();
});

