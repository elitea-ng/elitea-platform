import { describe, expect, it } from 'vitest';

import { withRouterBasepath } from './inAppHref';

describe('withRouterBasepath', () => {
  it('prefixes the deployed base path, with or without its trailing slash', () => {
    expect(withRouterBasepath('/app', '/credentials/create-credential/github')).toBe('/app/credentials/create-credential/github');
    expect(withRouterBasepath('/app/', '/settings/usage')).toBe('/app/settings/usage');
  });

  it('leaves the path alone in dev (no base path) and when it already carries the base path', () => {
    expect(withRouterBasepath('/', '/settings/usage')).toBe('/settings/usage');
    expect(withRouterBasepath(undefined, '/settings/usage')).toBe('/settings/usage');
    expect(withRouterBasepath('/app', '/app/settings/usage')).toBe('/app/settings/usage');
  });
});
