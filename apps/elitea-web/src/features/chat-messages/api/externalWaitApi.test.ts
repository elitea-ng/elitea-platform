/**
 * The "wait for CI" routes (ADR-0045 Amendment 1): 200, 404, 409, 429 with `Retry-After`, 403, and an answer that does
 * not fit. msw answers; the real mutator and HTTP client carry the call, so the envelope and the 429 header are real.
 */
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { WAIT_ID, WAIT_RESPONSE, waitFixture } from '../__tests__/externalWaitFixtures';
import { checkExternalWait, continueExternalWait, listExternalWaits } from './externalWaitApi';

const BASE = '/api/v2';
const PREFIX = `${BASE}/elitea_core/task/prompt_lib/00000007-0000-4000-8001-000000000000/${WAIT_RESPONSE}/external-waits`;

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('listExternalWaits', () => {
  it('reads the open waits of a response', async () => {
    server.use(http.get(PREFIX, () => HttpResponse.json({ waits: [waitFixture()] })));
    await expect(listExternalWaits('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE)).resolves.toEqual([waitFixture()]);
  });

  it('reads a wait that was not polled yet (checks and last_checked_at null)', async () => {
    server.use(http.get(PREFIX, () => HttpResponse.json({ waits: [waitFixture({ checks: null, last_checked_at: null, pr_number: null, sha: null })] })));
    const waits = await listExternalWaits('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE);
    expect(waits?.[0]?.checks).toBeNull();
  });

  it('answers undefined, not an empty list, when the read fails or the body does not fit', async () => {
    server.use(http.get(PREFIX, () => HttpResponse.json({ error: 'x' }, { status: 500 })));
    await expect(listExternalWaits('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE)).resolves.toBeUndefined();
    server.use(http.get(PREFIX, () => HttpResponse.json({ waits: [{ wait_id: 'nope' }] })));
    await expect(listExternalWaits('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE)).resolves.toBeUndefined();
  });

  it('never calls a route for an id that is not an id', async () => {
    await expect(listExternalWaits('7/../x', WAIT_RESPONSE)).resolves.toBeUndefined();
    await expect(listExternalWaits('00000007-0000-4000-8001-000000000000', '../../x')).resolves.toBeUndefined();
    await expect(listExternalWaits(undefined, WAIT_RESPONSE)).resolves.toBeUndefined();
  });
});

describe('checkExternalWait', () => {
  const answer = { wait_id: WAIT_ID, state: 'waiting', last_checked_at: '2026-12-20T14:06:00Z', checks: { total: 18, running: 1, passed: 17, failed: 0 } };
  const at = `${PREFIX}/${WAIT_ID}/check`;

  it('answers the new counts on 200', async () => {
    server.use(http.post(at, () => HttpResponse.json(answer)));
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'checked', answer });
  });

  it('reads 409 external_wait_not_open as closed (quiet), and any other 409 as unavailable', async () => {
    server.use(http.post(at, () => HttpResponse.json({ error: 'external_wait_not_open', message: 'm' }, { status: 409 })));
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'closed' });
    server.use(http.post(at, () => HttpResponse.json({ error: 'something_else' }, { status: 409 })));
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'refused', reason: 'unavailable' });
  });

  it('reads 429 external_wait_check_too_soon with its Retry-After seconds', async () => {
    server.use(http.post(at, () => HttpResponse.json({ error: 'external_wait_check_too_soon', message: 'm' }, { status: 429, headers: { 'Retry-After': '42' } })));
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'too_soon', retryAfterSeconds: 42 });
  });

  it('falls back to a default wait when a 429 names no seconds', async () => {
    server.use(http.post(at, () => HttpResponse.json({ error: 'external_wait_check_too_soon' }, { status: 429 })));
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'too_soon', retryAfterSeconds: 10 });
  });

  it('reads 404 and 403 as refusals', async () => {
    server.use(http.post(at, () => HttpResponse.json({ error: 'external_wait_not_found' }, { status: 404 })));
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'refused', reason: 'not_found' });
    server.use(http.post(at, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'refused', reason: 'forbidden' });
  });

  it('refuses a wait id that is not a uuid without calling the route', async () => {
    await expect(checkExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, '../x')).resolves.toEqual({ kind: 'refused', reason: 'invalid' });
  });
});

describe('continueExternalWait', () => {
  const at = `${PREFIX}/${WAIT_ID}/continue`;

  it('answers decided, and whether it was a replay', async () => {
    server.use(http.post(at, () => HttpResponse.json({ wait_id: WAIT_ID, state: 'decided', replay: true })));
    await expect(continueExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'continued', replay: true });
  });

  it('reads 409 as closed, 404 and 403 as refusals, and a 429 as unavailable (no such answer to a continue)', async () => {
    server.use(http.post(at, () => HttpResponse.json({ error: 'external_wait_not_open' }, { status: 409 })));
    await expect(continueExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'closed' });
    server.use(http.post(at, () => HttpResponse.json({ error: 'external_wait_not_found' }, { status: 404 })));
    await expect(continueExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'refused', reason: 'not_found' });
    server.use(http.post(at, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    await expect(continueExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'refused', reason: 'forbidden' });
    server.use(http.post(at, () => HttpResponse.json({ error: 'x' }, { status: 429, headers: { 'Retry-After': '3' } })));
    await expect(continueExternalWait('00000007-0000-4000-8001-000000000000', WAIT_RESPONSE, WAIT_ID)).resolves.toEqual({ kind: 'refused', reason: 'unavailable' });
  });
});
