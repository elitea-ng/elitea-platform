import { PROJECT_LIST_SEGMENT } from '@/api/queries/projects';
import type { ConfigContext } from 'expo/config';

import appConfig from '../../app.config';
import { devSignInEnabled, pickDefaultProject, signInWithPat } from './devSignIn';
import type { BaseFetch } from '@/api/middleware';
import { DEVICE_KEYS, SECURE_KEYS, bindWorkspace } from '@/security/secureStorage';
import { __resetRegistryForTests } from '@/security/workspaceRegistry';
import { __resetSessionForTests, getBearerToken, getSession, setSession } from '@/state/session';
import type { FakeSecureStore } from '@/test/fakeSecureStore';

import { TEST_WORKSPACE, registryValue, wsKey } from '@/test/fakeSecureStore';
import { gid } from '@/test/ids';
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const store = jest.requireMock<FakeSecureStore>('expo-secure-store');
const ORIGIN = 'https://ai.example.com';

describe('developer sign-in gate', () => {
  it('is on exactly in development builds', () => {
    expect(devSignInEnabled(true)).toBe(true);
    expect(devSignInEnabled(false)).toBe(false);
  });

  it('has no configuration switch a release build could carry', () => {
    const extra = appConfig({ config: {} } as ConfigContext).extra ?? {};
    expect(Object.keys(extra).filter((key) => /dev.?sign.?in/i.test(key))).toEqual([]);
  });
});

describe('pickDefaultProject', () => {
  it('returns the first project that is not suspended', () => {
    expect(pickDefaultProject([{ id: gid(3), suspended: true }, { id: gid(5), suspended: false }, { id: gid(7) }])).toBe(gid(5));
    expect(pickDefaultProject([{ id: gid(3), suspended: true }])).toBeNull();
    expect(pickDefaultProject([])).toBeNull();
  });
});

describe('signInWithPat', () => {
  const project = (id: number, suspended = false) => ({
    id: gid(id),
    name: `p${id}`,
    owner_id: 1,
    plugins: [],
    groups: [],
    keycloak_groups: {},
    suspended,
    create_success: true,
  });

  function serverReturning(status: number, body: unknown) {
    const calls: { url: string; auth: string | null }[] = [];
    const fetch: BaseFetch = jest.fn(async (input: Request, init?: RequestInit) => {
      calls.push({ url: input.url, auth: new Headers(init?.headers).get('Authorization') });
      return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
    });
    return { fetch, calls };
  }

  beforeEach(() => {
  bindWorkspace(TEST_WORKSPACE);
    __resetSessionForTests();
    store.values.clear();
    jest.clearAllMocks();
    setSession({ hydrated: true, serverOrigin: ORIGIN });
    jest.spyOn(console, 'warn').mockImplementation(() => {});
  });

  let afterThis: (() => void) | null = null;
  afterEach(() => {
    afterThis?.();
    afterThis = null;
    jest.restoreAllMocks();
  });

  it('validates the token with listProjects, stores it device-only and signs in', async () => {
    const { fetch, calls } = serverReturning(200, [project(2, true), project(4)]);

    const result = await signInWithPat('  candidate-token \n', { fetch, enabled: true });

    expect(result).toEqual({ ok: true, projectId: gid(4) });
    expect(calls).toEqual([
      { url: `${ORIGIN}/api/v2/projects/project/default/${PROJECT_LIST_SEGMENT}`, auth: 'Bearer candidate-token' },
    ]);
    expect(store.values.get(wsKey(SECURE_KEYS.pat))).toBe('candidate-token');
    expect(store.values.get(wsKey(SECURE_KEYS.credentialKind))).toBe('pat');
    for (const call of store.setItemAsync.mock.calls) {
      expect(call[2]).toEqual({ keychainAccessible: store.WHEN_UNLOCKED_THIS_DEVICE_ONLY });
    }
    expect(getSession().credential).toEqual({ kind: 'pat' });
    expect(getSession().projectId).toBe(gid(4));
    expect(getBearerToken()).toBe('candidate-token');
  });

  // Issue 2960: a token in the elitea_pat_ format is one opaque string, sent
  // and stored unchanged (no JWT shape is assumed anywhere).
  it('signs in with a token in the elitea_pat_ format unchanged', async () => {
    const v2 = 'elitea_pat_42_q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2k';
    const { fetch, calls } = serverReturning(200, [project(4)]);
    await expect(signInWithPat(v2, { fetch, enabled: true })).resolves.toEqual({ ok: true, projectId: gid(4) });
    expect(calls[0]?.auth).toBe(`Bearer ${v2}`);
    expect(store.values.get(wsKey(SECURE_KEYS.pat))).toBe(v2);
    expect(getBearerToken()).toBe(v2);
  });

  // F2: the slot becomes the launch default only once it has signed in.
  it('makes the signed-in slot the active workspace', async () => {
    __resetRegistryForTests();
    store.values.set(DEVICE_KEYS.workspaces, registryValue([TEST_WORKSPACE, 'bbbbbbbbbbbb'], 'bbbbbbbbbbbb'));
    setSession({ returnWorkspaceId: 'bbbbbbbbbbbb' });
    const { fetch } = serverReturning(200, [project(4)]);
    await expect(signInWithPat('tok', { fetch, enabled: true })).resolves.toEqual({ ok: true, projectId: gid(4) });
    expect(JSON.parse(store.values.get(DEVICE_KEYS.workspaces)!).active).toBe(TEST_WORKSPACE);
    expect(getSession().returnWorkspaceId).toBeNull();
  });

  // WS-SEC-3: a switch between the writes must not move them, or the PAT, to the other workspace.
  it('keeps every write in the workspace it signed in to and does not activate after a switch', async () => {
    setSession({ workspaceId: TEST_WORKSPACE });
    const B = 'bbbbbbbbbbbb';
    const write = store.setItemAsync.getMockImplementation()!;
    afterThis = () => store.setItemAsync.mockImplementation(write);
    store.setItemAsync.mockImplementation(async (key: string, value: string) => {
      store.values.set(key, value);
      if (key === wsKey(SECURE_KEYS.pat)) {
        bindWorkspace(B);
        setSession({ serverOrigin: 'https://b.example.com', workspaceId: B });
      }
    });
    const { fetch } = serverReturning(200, [project(4)]);
    await expect(signInWithPat('tok', { fetch, enabled: true })).resolves.toEqual({ ok: false, error: 'not_connected' });
    expect([...store.values.keys()].filter((k) => k.startsWith(`az.ws.${B}.`))).toEqual([]);
    expect(store.values.get(wsKey(SECURE_KEYS.credentialKind))).toBe('pat');
    expect(getBearerToken()).toBeNull();
    expect(getSession().credential).toBeNull();
  });

  it('reports a rejected token without storing it or ending the session', async () => {
    const { fetch } = serverReturning(401, { error: 'Unauthorized' });
    await expect(signInWithPat('bad', { fetch, enabled: true })).resolves.toEqual({ ok: false, error: 'rejected' });
    expect(store.setItemAsync).not.toHaveBeenCalled();
    expect(getSession().serverOrigin).toBe(ORIGIN);
    expect(getSession().credential).toBeNull();
  });

  it("reports an unreachable server as can't reach", async () => {
    const fetch: BaseFetch = async () => {
      throw new TypeError('Network request failed');
    };
    await expect(signInWithPat('tok', { fetch, enabled: true })).resolves.toEqual({ ok: false, error: 'unreachable' });
    expect(store.setItemAsync).not.toHaveBeenCalled();
  });

  it('refuses when there is no usable project', async () => {
    const { fetch } = serverReturning(200, [project(2, true)]);
    await expect(signInWithPat('tok', { fetch, enabled: true })).resolves.toEqual({ ok: false, error: 'no_project' });
    expect(getSession().credential).toBeNull();
  });

  it('does nothing when developer sign-in is disabled', async () => {
    const { fetch } = serverReturning(200, [project(1)]);
    await expect(signInWithPat('tok', { fetch, enabled: false })).resolves.toEqual({ ok: false, error: 'disabled' });
    expect(fetch).not.toHaveBeenCalled();
  });

  it('rejects an empty token without a request', async () => {
    const { fetch } = serverReturning(200, [project(1)]);
    await expect(signInWithPat('   ', { fetch, enabled: true })).resolves.toEqual({ ok: false, error: 'empty' });
    expect(fetch).not.toHaveBeenCalled();
  });
});
