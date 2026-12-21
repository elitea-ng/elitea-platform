/**
 * The SAML identity provider of the SAML journeys (issue 3459), and its
 * registration on the stack as an operator registers one.
 *
 * The IdP is `conformance/nativeclient/samlidp` run as the `saml-idp`
 * service (deploy/docker-compose.e2e-standalone.yml, profile `saml`; natively
 * deploy/native/e2e-standalone.mjs). Its signing key is generated at start,
 * so its `GET /status` hands over the certificate, entity id and SSO URL,
 * and `registerSamlProvider` authors the provider with them through the
 * admin identity-provider API (`PUT /admin/identity_providers/administration/{key}`)
 * as the global administrator. No seed and no SQL: the provider row is the
 * product's own write, and the sign-in then runs the real SAML plane.
 *
 * The browser reaches the IdP at `saml.localhost`, a different site from the
 * app on `localhost`. That is what makes the ACS POST cross-site, the case
 * the same-site hop (#3178) exists for.
 */
import { expect, request as playwrightRequest, type APIRequestContext } from '@playwright/test';

import { API_BASE } from './api';
import { API_REASON_HEADERS } from './dangerousAction';
import { BASE_URL, STORAGE_STATE } from '../../playwright.config';

const SAML_PORT = process.env['E2E_SAML_PORT'] ?? '9410';

/** Where the browser reaches the IdP. */
export const SAML_IDP_ORIGIN = `http://saml.localhost:${SAML_PORT}`;

/** The IdP's status answer: the registration values and its counters. */
export interface SamlIdpStatus {
  entity_id: string;
  sso_url: string;
  certificate_pem: string;
  /** Authentication requests answered with an assertion. */
  requests: number;
  /** Those that carried ForceAuthn="true". */
  force_authn_requests: number;
}

/** The provider key the journeys register. */
const SAML_PROVIDER_KEY = 'e2e-saml';

const PROVIDER_URL = `${API_BASE}/admin/identity_providers/administration/${SAML_PROVIDER_KEY}`;

/**
 * Reads the IdP's status. Addressed at 127.0.0.1 rather than saml.localhost:
 * Node resolves `*.localhost` only through the system resolver, which a
 * runner image need not configure; the browser resolves it to loopback by
 * itself.
 */
export async function readSamlIdpStatus(api: APIRequestContext): Promise<SamlIdpStatus> {
  const response = await api.get(`http://127.0.0.1:${SAML_PORT}/status`, { timeout: 10_000 });
  expect(response.status(), 'the saml-idp service answers (scripts/e2e-stack.sh saml starts it)').toBe(200);
  return (await response.json()) as SamlIdpStatus;
}

/** A registered provider: the IdP's status at registration, and its removal. */
export interface RegisteredSamlProvider {
  status: SamlIdpStatus;
  remove: () => Promise<void>;
}

/**
 * Authors the SAML provider from the IdP's live status, as the global
 * administrator. The SP entity id and the ACS URL are the stack's own
 * (`BASE_URL`): the AuthnRequest names them, and the assertion's audience
 * must match. `remove` deletes the provider again, so the OIDC-only stack
 * the other journeys see comes back.
 */
export async function registerSamlProvider(): Promise<RegisteredSamlProvider> {
  const owner = await playwrightRequest.newContext({
    baseURL: BASE_URL,
    storageState: STORAGE_STATE.personas.super_admin,
  });
  // A failed status read or save disposes the context: the caller's cleanup
  // has nothing to remove yet.
  let status: SamlIdpStatus;
  try {
    status = await readSamlIdpStatus(owner);
    const saved = await owner.put(PROVIDER_URL, {
      headers: API_REASON_HEADERS,
      data: {
        kind: 'saml',
        display_name: 'E2E SAML',
        enabled: true,
        saml: {
          idp_entity_id: status.entity_id,
          idp_sso_url: status.sso_url,
          idp_certificates: [status.certificate_pem],
          sp_entity_id: `${BASE_URL}/auth/saml/metadata`,
          acs_url: `${BASE_URL}/auth/saml/acs`,
          email_attribute: 'email',
        },
      },
    });
    expect([200, 201], `register the SAML provider: ${await saved.text()}`).toContain(saved.status());
  } catch (error) {
    await owner.dispose();
    throw error;
  }
  return {
    status,
    remove: async () => {
      try {
        const removed = await owner.delete(PROVIDER_URL, { headers: API_REASON_HEADERS });
        expect([200, 204, 404], `remove the SAML provider: ${await removed.text()}`).toContain(removed.status());
      } finally {
        await owner.dispose();
      }
    },
  };
}
