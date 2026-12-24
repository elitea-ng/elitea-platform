/**
 * The support reference on API failures (ADR-0058 E8.13c, issue 2451): a
 * request made through the client that the server answers with a non-2xx
 * keeps `X-Elitea-Support-Ref` on its `ApiError`, also for a body-less 5xx
 * (a proxy in front of the platform), with the body's `support_ref` as the
 * fallback. A request that got no answer has none.
 */
import { createApiClient } from '@/api/client';
import { ApiError, safeSupportRef, supportRefOfError, unwrap } from '@/api/errors';
import type { BaseFetch } from '@/api/middleware';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const ORIGIN = 'https://ai.example.com';

function answering(respond: () => Response | Promise<Response>): BaseFetch {
  return jest.fn(async () => respond());
}

function signIn() {
  setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(1) });
  setCredential({ kind: 'pat', token: 'pat-secret' });
}

const listProjects = (client: ReturnType<typeof createApiClient>) =>
  client.GET('/projects/project/default/{public_project_id}', {
    params: { path: { public_project_id: gid(1) } },
  });

async function failureOf(fetch: BaseFetch): Promise<ApiError> {
  const client = createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch });
  try {
    await unwrap(listProjects(client));
  } catch (error) {
    if (error instanceof ApiError) return error;
    throw error;
  }
  throw new Error('expected a failure');
}

beforeEach(() => {
  __resetSessionForTests();
  signIn();
  jest.spyOn(console, 'warn').mockImplementation(() => {});
});

afterEach(() => jest.restoreAllMocks());

describe('ApiError.supportRef', () => {
  it('keeps the header of an HTTP failure', async () => {
    const error = await failureOf(
      answering(
        () =>
          new Response(JSON.stringify({ error: 'forbidden', support_ref: 'sr-body-ignored' }), {
            status: 403,
            headers: { 'Content-Type': 'application/json', 'X-Elitea-Support-Ref': 'sr-0123456789abcdef' },
          }),
      ),
    );
    expect(error.kind).toBe('http');
    expect(error.status).toBe(403);
    expect(error.code).toBe('forbidden');
    expect(error.supportRef).toBe('sr-0123456789abcdef');
  });

  it('keeps the header of a body-less 5xx', async () => {
    const error = await failureOf(
      answering(() => new Response(null, { status: 502, headers: { 'X-Elitea-Support-Ref': 'sr-proxy-1' } })),
    );
    expect(error.kind).toBe('http');
    expect(error.status).toBe(502);
    expect(error.supportRef).toBe('sr-proxy-1');
  });

  it("falls back to the body's support_ref", async () => {
    const error = await failureOf(
      answering(
        () =>
          new Response(JSON.stringify({ error: 'internal', support_ref: 'sr-body-1' }), {
            status: 500,
            headers: { 'Content-Type': 'application/json' },
          }),
      ),
    );
    expect(error.supportRef).toBe('sr-body-1');
  });

  it('drops a value that is not a plain identifier', async () => {
    const error = await failureOf(
      answering(() => new Response(null, { status: 500, headers: { 'X-Elitea-Support-Ref': '<b>call me</b>' } })),
    );
    expect(error.supportRef).toBeUndefined();
    expect(safeSupportRef('x'.repeat(129))).toBeUndefined();
  });

  it('has none when no answer arrived', async () => {
    const error = await failureOf(
      answering(() => {
        throw new TypeError('Network request failed');
      }),
    );
    expect(error.kind).toBe('network');
    expect(error.supportRef).toBeUndefined();
    expect(supportRefOfError(error)).toBeUndefined();
  });
});
