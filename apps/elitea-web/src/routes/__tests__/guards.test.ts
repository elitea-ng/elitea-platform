import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { AuthContext, AuthUser, RouterContext } from '@/app/router-context';
import { resetConfigForTests } from '@/shared/config/get-config';

import { decideIndexRoute } from '../-guards/indexRoute';
import { requirePermission } from '../-guards/requirePermission';
import { skillsLegacyIdRedirect } from '../-guards/skillsGuard';

/**
 * Guard tests (spec §9.3 R1; PERM-058/059/060; task RED/GREEN (b)(c)(d)(f)).
 *
 * `beforeLoad` guards throw a TanStack Router redirect `Response` (verified
 * against the installed `@tanstack/router-core@1.170.18`'s `redirect()`:
 * it builds a `Response` with `.options` carrying the navigation target,
 * and only throws it itself when `opts.throw` is set — every guard in this
 * unit calls `throw redirect({...})` explicitly, so the assertion here is
 * "catch the thrown Response, read `.options.to`").
 */

const VALID_TRIO = {
  VITE_SERVER_URL: 'https://elitea.example',
  VITE_BASE_URI: '/app/',
  VITE_PUBLIC_PROJECT_ID: '11',
} as const;

function stubValidConfig(): void {
  for (const [key, value] of Object.entries(VALID_TRIO)) {
    vi.stubEnv(key, value);
  }
}

function makeContext(user: AuthUser | undefined, selectedProjectId: string | undefined): { context: RouterContext } {
  const auth: AuthContext = {
    getUser: () => user,
    getSelectedProjectId: () => selectedProjectId,
  };
  return { context: { auth } };
}

function catchRedirectTarget(fn: () => void): string {
  try {
    fn();
  } catch (thrown) {
    expect(thrown).toBeInstanceOf(Response);
    const response = thrown as Response & { options?: { to?: string } };
    return response.options?.to ?? '';
  }
  throw new Error('expected a redirect to be thrown');
}

beforeEach(() => {
  resetConfigForTests();
  stubValidConfig();
});

afterEach(() => {
  vi.unstubAllEnvs();
  resetConfigForTests();
});

describe('guards > Skills legacy id link (#3695)', () => {
  it('redirects /skills/<GUID> to that skill editor under the all tab', () => {
    let thrown: unknown;
    try {
      skillsLegacyIdRedirect('00000058-0000-4000-8001-000000000000');
    } catch (error) {
      thrown = error;
    }
    expect(thrown).toBeInstanceOf(Response);
    const options = (
      thrown as Response & { options?: { to?: string; params?: unknown; search?: unknown; replace?: boolean } }
    ).options;
    expect(options?.to).toBe('/skills/$tab/$skillId');
    expect(options?.params).toEqual({ tab: 'all', skillId: '00000058-0000-4000-8001-000000000000' });
    expect(options?.replace).toBe(true);
    expect(options?.search).toBe(true);
  });

  it.each(['all', 'latest', '58a', '58', ''])('leaves the tab %j alone', (tab) => {
    expect(() => {
      skillsLegacyIdRedirect(tab);
    }).not.toThrow();
  });
});

describe('guards > IndexRoute', () => {
  it('RED/GREEN (d), branch 1: loading while user.id is unknown', () => {
    expect(decideIndexRoute(undefined)).toEqual({ kind: 'loading' });
    expect(decideIndexRoute({})).toEqual({ kind: 'loading' });
  });

  it('RED/GREEN (d), branch 2: redirects to /onboarding when the user has no personal_project_id', () => {
    expect(decideIndexRoute({ id: 'u1' })).toEqual({ kind: 'redirect', to: '/onboarding' });
  });

  it('RED/GREEN (d), branch 3: redirects to /chat once both id and personal_project_id are known', () => {
    expect(decideIndexRoute({ id: 'u1', personal_project_id: 'p1' })).toEqual({
      kind: 'redirect',
      to: '/chat',
    });
  });
});

describe('guards > requirePermission (P8 fix)', () => {
  it('RED/GREEN (f): blocks an unauthorized route — user lacks the required permission, real redirect fires', () => {
    const guard = requirePermission(['models.chat.folders.get'], '/onboarding');
    const to = catchRedirectTarget(() => {
      guard(makeContext({ id: 'u1', permissions: ['some.other.permission'] }, undefined));
    });
    expect(to).toBe('/onboarding');
  });

  it('allows through when the user HAS one of the required permissions', () => {
    const guard = requirePermission(['models.chat.folders.get'], '/onboarding');
    expect(() => {
      guard(makeContext({ id: 'u1', permissions: ['models.chat.folders.get'] }, undefined));
    }).not.toThrow();
  });

  it('does not block while permissions are not yet loaded (parity with old ProtectedRoute LoadingPage branch)', () => {
    const guard = requirePermission(['models.chat.folders.get'], '/onboarding');
    expect(() => {
      guard(makeContext({ id: 'u1' }, undefined));
    }).not.toThrow();
  });

  it('the artifacts permission guard redirects to /agents (spec §8.1 ROUTE-048 fallback)', () => {
    const guard = requirePermission(['configuration.artifacts.artifacts.view'], '/agents');
    const to = catchRedirectTarget(() => {
      guard(makeContext({ id: 'u1', permissions: [] }, undefined));
    });
    expect(to).toBe('/agents');
  });
});
