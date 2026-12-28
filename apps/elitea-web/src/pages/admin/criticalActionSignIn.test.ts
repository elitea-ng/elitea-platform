import { afterEach, describe, expect, it, vi, type Mock } from 'vitest';

import { saveReauthenticationDraft } from '@/shared/api/auth/reauthentication';
import { EliteaApiError, type ReplayableRequest } from '@/shared/api/generated/mutator';

import { criticalActionOf, signInAgainForCriticalAction, takeCriticalActionReplay } from './criticalActionSignIn';

const PAGE = '/console/users?q=1';

const SET_ADMIN_ROLE: ReplayableRequest = {
  method: 'POST',
  url: '/console/auth_users/console',
  headers: { 'content-type': 'application/json' },
  body: JSON.stringify({ action: 'set_admin_role', user_id: '00000007-0000-4000-8001-000000000000', role_names: ['admin'], reason_code: 'request', reason: 'ticket 1' }),
};

function refused(request: ReplayableRequest | undefined, method: string | null = 'oidc'): EliteaApiError {
  return new EliteaApiError(
    {
      kind: 'http',
      status: 401,
      url: '/api/v2/x',
      body: { error: { code: 'reauthentication_required' }, reauthentication: { max_age: 900, method } },
    },
    request,
  );
}

function navigator(): { assign: Mock<(url: string) => void>; currentPath: () => string } {
  return { assign: vi.fn<(url: string) => void>(), currentPath: () => PAGE };
}

afterEach(() => {
  window.sessionStorage.clear();
});

describe('criticalActionOf', () => {
  it('names the critical entry of a write by its route', () => {
    expect(criticalActionOf('POST', '/console/auth_users/console')).toBe(
      'POST /api/v2/console/auth_users/{mode} set_admin_role',
    );
    expect(criticalActionOf('DELETE', '/projects/project/console/12?x=1')).toBe(
      'DELETE /api/v2/projects/project/{mode}/{projectID}',
    );
  });

  it('names a route with several critical outcomes by the route alone, never by one outcome', () => {
    expect(criticalActionOf('PUT', '/console/identity_providers/console/corporate')).toBe(
      'PUT /api/v2/console/identity_providers/console/{key}',
    );
  });

  it('names nothing for a route that is not critical', () => {
    expect(criticalActionOf('POST', '/auth/token/')).toBeNull();
    expect(criticalActionOf('GET', '/console/auth_users/console')).toBeNull();
    expect(criticalActionOf('POST', '/console/auth_users/console/extra')).toBeNull();
  });
});

describe('the round trip', () => {
  it('keeps the refused write with its reason, starts the sign-in the server named, and returns to the page', () => {
    const nav = navigator();
    expect(signInAgainForCriticalAction(refused(SET_ADMIN_ROLE), nav)).toBe('started');
    expect(nav.assign).toHaveBeenCalledWith(
      `/auth/oidc/login?max_age=900&target_to=${encodeURIComponent(PAGE)}`,
    );

    const replay = takeCriticalActionReplay(PAGE);
    expect(replay).toEqual({ action: 'POST /api/v2/console/auth_users/{mode} set_admin_role', request: SET_ADMIN_ROLE, page: PAGE });
    expect(JSON.parse(replay?.request?.body ?? '{}')).toMatchObject({ reason_code: 'request', reason: 'ticket 1' });
    // Read once.
    expect(takeCriticalActionReplay(PAGE)).toBeNull();
  });

  it('uses the Form password prompt on a Form deployment', () => {
    const nav = navigator();
    expect(signInAgainForCriticalAction(refused(SET_ADMIN_ROLE, 'form'), nav)).toBe('started');
    expect(nav.assign).toHaveBeenCalledWith(`/auth/form/reauthenticate?target_to=${encodeURIComponent(PAGE)}`);
  });

  it('says unavailable, and keeps nothing, when the session has no sign-in to renew (a sealed session)', () => {
    const nav = navigator();
    expect(signInAgainForCriticalAction(refused(SET_ADMIN_ROLE, null), nav)).toBe('unavailable');
    expect(nav.assign).not.toHaveBeenCalled();
    expect(takeCriticalActionReplay(PAGE)).toBeNull();
  });

  it('ignores every other failure', () => {
    const nav = navigator();
    expect(signInAgainForCriticalAction(new Error('boom'), nav)).toBe('none');
    expect(signInAgainForCriticalAction(refused(undefined), nav)).toBe('none');
    expect(signInAgainForCriticalAction(refused({ ...SET_ADMIN_ROLE, url: '/auth/token/' }), nav)).toBe('none');
    expect(nav.assign).not.toHaveBeenCalled();
  });

  it('keeps a write of a route that carries a secret by name only, and asks to repeat it', () => {
    const nav = navigator();
    const providerKey = {
      method: 'POST' as const,
      url: '/console/gateway/providers',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ name: 'p', api_key: 'sk-secret', reason_code: 'request' }),
    };
    expect(signInAgainForCriticalAction(refused(providerKey), nav)).toBe('started');
    const stored = Array.from({ length: window.sessionStorage.length }, (_, i) => window.sessionStorage.key(i) ?? '')
      .map((key) => window.sessionStorage.getItem(key) ?? '')
      .join('\n');
    expect(stored).toContain('gateway/providers');
    expect(stored).not.toContain('sk-secret');
    expect(takeCriticalActionReplay(PAGE)).toEqual({ action: 'POST /api/v2/console/gateway/providers', page: PAGE });

    const rotate = { method: 'POST' as const, url: '/console/scim_clients/console/4/rotate', headers: undefined, body: undefined };
    expect(signInAgainForCriticalAction(refused(rotate), nav)).toBe('started');
    expect(takeCriticalActionReplay(PAGE)?.request).toBeUndefined();
  });

  it('returns to the page even when the page rewrote its query', () => {
    signInAgainForCriticalAction(refused(SET_ADMIN_ROLE), navigator());
    expect(takeCriticalActionReplay('/console/users?q=2&sort=name')?.request).toEqual(SET_ADMIN_ROLE);
  });

  it('drops a kept write for another page, or one that names a route that is not critical', () => {
    signInAgainForCriticalAction(refused(SET_ADMIN_ROLE), navigator());
    expect(takeCriticalActionReplay('/console/roles')).toBeNull();

    saveReauthenticationDraft('admin-critical-action', {
      action: 'POST /api/v2/console/auth_users/{mode} set_admin_role',
      request: { ...SET_ADMIN_ROLE, url: '/auth/token/' },
      page: PAGE,
    });
    expect(takeCriticalActionReplay(PAGE)).toBeNull();

    saveReauthenticationDraft('admin-critical-action', { action: 'x', request: { method: 'GET', url: '/console/x' }, page: PAGE });
    expect(takeCriticalActionReplay(PAGE)).toBeNull();

    // A name-only draft must name a route that is never replayed.
    saveReauthenticationDraft('admin-critical-action', {
      action: 'POST /api/v2/console/auth_users/{mode} set_admin_role',
      page: PAGE,
    });
    expect(takeCriticalActionReplay(PAGE)).toBeNull();
    // A full draft of a route that is never replayed is dropped.
    saveReauthenticationDraft('admin-critical-action', {
      action: 'POST /api/v2/console/gateway/providers',
      request: { method: 'POST', url: '/console/gateway/providers', body: '{}' },
      page: PAGE,
    });
    expect(takeCriticalActionReplay(PAGE)).toBeNull();
  });

  it('drops a draft kept before the address changed: its write is not replayed, and nothing stays in the storage', () => {
    // A write kept under the previous address (the kept action carries the previous route name too).
    saveReauthenticationDraft('admin-critical-action', {
      action: 'POST /api/v2/admin/auth_users/{mode} set_admin_role', // Until 9.x: a draft kept before the address changed
      request: { ...SET_ADMIN_ROLE, url: '/admin/auth_users/administration' }, // Until 9.x: the previous address
      page: PAGE,
    });
    expect(takeCriticalActionReplay(PAGE)).toBeNull();
    expect(window.sessionStorage.length).toBe(0);

    // The same write named by the previous url under the current action name is refused too: the url decides.
    saveReauthenticationDraft('admin-critical-action', {
      action: 'POST /api/v2/console/auth_users/{mode} set_admin_role',
      request: { ...SET_ADMIN_ROLE, url: '/admin/auth_users/administration' }, // Until 9.x: the previous address
      page: PAGE,
    });
    expect(takeCriticalActionReplay(PAGE)).toBeNull();
    expect(window.sessionStorage.length).toBe(0);

    // A name-only draft of the previous address is not offered again.
    saveReauthenticationDraft('admin-critical-action', { action: 'POST /api/v2/admin/gateway/providers', page: PAGE }); // Until 9.x: a draft kept before the address changed
    expect(takeCriticalActionReplay(PAGE)).toBeNull();
    expect(window.sessionStorage.length).toBe(0);
  });
});
