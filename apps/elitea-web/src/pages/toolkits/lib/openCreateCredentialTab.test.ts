import { afterEach, describe, expect, it, vi } from 'vitest';

import { openCreateCredentialTab } from './openCreateCredentialTab';

afterEach(() => {
  vi.restoreAllMocks();
});

describe('openCreateCredentialTab', () => {
  it('opens the create-credential page in a new tab and leaves this one (and the toolkit form) alone', () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null);
    // A deployed build: `href` is the in-router path, `publicHref` the address the browser opens (issue 3389).
    const buildLocation = vi.fn().mockReturnValue({ href: '/credentials/create-credential/github', publicHref: '/app/credentials/create-credential/github' });

    openCreateCredentialTab({ buildLocation } as never, 'github');

    expect(buildLocation).toHaveBeenCalledWith({
      to: '/credentials/create-credential/$credentialType',
      params: { credentialType: 'github' },
    });
    expect(open).toHaveBeenCalledWith('/app/credentials/create-credential/github', '_blank', 'noopener');
  });
});
