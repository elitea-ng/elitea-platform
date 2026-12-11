/**
 * Journey: an ordinary SAML sign-in through the E2E SAML IdP mock (issue
 * 3459, criterion 1).
 *
 * Runs only in the `saml` project, through `scripts/e2e-stack.sh saml`: that
 * verb starts the `saml-idp` service and runs elitea-main with secure
 * cookies, because the SAML request cookie must be SameSite=None (and so
 * Secure) to come back on the IdP's cross-site POST. Chromium keeps a Secure
 * cookie on http://localhost; WebKit does not, so the project is Chromium
 * only.
 *
 * The provider is registered here through the admin identity-provider API
 * (fixtures/samlProvider.ts) and removed after, so the stack the other
 * journeys see stays OIDC-only. The person is `e2e-saml-user@autotest.local`,
 * an address the seed does not create: the first SAML sign-in provisions it,
 * as it would provision a new employee.
 *
 * An ordinary sign-in sends no ForceAuthn, binds no session, and so never
 * hops (saml_hop.go): the IdP's POST lands on the ACS once, and the browser
 * comes back to the target signed in.
 */
import { test, expect } from '@playwright/test';

import { readSamlIdpStatus, registerSamlProvider, SAML_IDP_ORIGIN } from '../../../fixtures/samlProvider';
import { BASE_URL } from '../../../../playwright.config';

const PERSON = 'e2e-saml-user@autotest.local';

test('an ordinary SAML sign-in goes through the IdP mock and lands signed in', async ({ browser }) => {
  test.setTimeout(90_000);
  const provider = await registerSamlProvider();
  const context = await browser.newContext({ storageState: { cookies: [], origins: [] } });
  try {
    const page = await context.newPage();
    const acsPosts: string[] = [];
    page.on('request', (request) => {
      if (request.method() === 'POST' && new URL(request.url()).pathname === '/auth/saml/acs') {
        // The page that posted it (the frame has not committed the answer yet).
        acsPosts.push(new URL(request.frame().url()).origin);
      }
    });

    const target = '/app/';
    await page.goto(
      `${BASE_URL}/auth/saml/login?login_hint=${encodeURIComponent(PERSON)}&target_to=${encodeURIComponent(target)}`,
      { waitUntil: 'domcontentloaded' },
    );
    await page.waitForURL(`${BASE_URL}${target}**`, { timeout: 20_000 });

    const info = await page.request.get(`${BASE_URL}/auth/info`);
    expect(await info.json(), 'the SAML round trip established a session').toMatchObject({
      authenticated: true,
      email: PERSON,
    });

    // One assertion, from the IdP, without ForceAuthn, posted once.
    const after = await readSamlIdpStatus(page.request);
    expect(after.requests - provider.status.requests, 'the IdP answered one authentication request').toBe(1);
    expect(
      after.force_authn_requests - provider.status.force_authn_requests,
      'an ordinary sign-in forces nothing',
    ).toBe(0);
    expect(acsPosts, 'the IdP posted to the ACS once, cross-site, and nothing hopped').toEqual([SAML_IDP_ORIGIN]);
  } finally {
    await context.close();
    await provider.remove();
  }
});
