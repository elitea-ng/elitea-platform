/**
 * The security signals the e2e stack's ledger holds for the Signals journeys
 * (issue 3640).
 *
 * The stack's elitea-main reads a test-only signal key that platform-material
 * generates at stack start (`deploy/docker-compose.e2e-standalone.yml`), so
 * its ledger accepts signals. `auth.setup.ts` seeds a few through the real
 * request path, never with SQL: the member persona holds no administration
 * permission, so each read below is refused by the central administration
 * gate, and each refusal is one `access.authz_denied` (the access signal
 * sink, the request-path buffer, ingest). Repeated refusals of one caller may
 * coalesce into one row; the journeys need one.
 */
import { expect, type APIRequestContext } from '@playwright/test';

import { BASE_URL } from '../../playwright.config';

/** The type of the seeded signals. */
export const SEEDED_SIGNAL_TYPE = 'access.authz_denied';

/** The administration reads the member persona is refused. */
const REFUSED_READS = [
  '/api/v2/admin/security_signals',
  '/api/v2/admin/security_signals/aggregates',
  '/api/v2/admin/security_signals/posture',
] as const;

/**
 * Seeds the signals with the member persona's signed-in request context.
 * Best effort: the persona's sign-in, which every journey depends on, never
 * fails on it. A seed that recorded nothing fails only the Signals journeys
 * (`seededSignalId`), with the statuses logged here.
 */
export async function seedSecuritySignals(request: APIRequestContext): Promise<void> {
  for (const route of REFUSED_READS) {
    const answer = await request.get(`${BASE_URL}${route}`).catch(() => undefined);
    if (answer?.status() !== 403) {
      // eslint-disable-next-line no-console -- the cause next to the Signals journeys' failure, never a setup failure
      console.warn(`security signal seed: ${route} answered ${answer?.status() ?? 'no response'} for the member persona, not 403`);
    }
  }
}

/**
 * The id of the newest seeded signal, read from the real list route with an
 * administrator's request context. Ingest is asynchronous (the request-path
 * buffer), so it waits for the row.
 */
export async function seededSignalId(request: APIRequestContext): Promise<string> {
  let id = '';
  await expect
    .poll(
      async () => {
        const answer = await request.get(`${BASE_URL}/api/v2/admin/security_signals`, {
          params: { type: SEEDED_SIGNAL_TYPE, limit: 1 },
        });
        if (answer.status() !== 200) return '';
        const body = (await answer.json()) as { readonly signals: readonly { readonly signal_id: string }[] };
        id = body.signals[0]?.signal_id ?? '';
        return id;
      },
      {
        message: 'the seeded access.authz_denied signal is in the ledger (see the setup log for the seed statuses)',
        timeout: 30_000,
      },
    )
    .not.toBe('');
  return id;
}
