import { act, render } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { announceAdminDeepLink, readAdminDeepLink, useAdminDeepLink, type AdminDeepLink } from './adminDeepLink';

function Probe({ apply }: { readonly apply: (link: AdminDeepLink) => void }): null {
  useAdminDeepLink(apply);
  return null;
}

afterEach(() => {
  window.history.replaceState(null, '', '/');
});

describe('the palette deep link', () => {
  it('reads the query and the section of the address', () => {
    window.history.replaceState(null, '', '/admin/app/users?q=ada#chat_limits');
    expect(readAdminDeepLink()).toEqual({ q: 'ada', hash: 'chat_limits' });
  });

  it('reads a value the router quoted because it reads as JSON as the plain text', () => {
    window.history.replaceState(null, '', '/admin/app/projects?q=%222024%22');
    expect(readAdminDeepLink().q).toBe('2024');
    window.history.replaceState(null, '', '/admin/app/projects?q=%22half');
    expect(readAdminDeepLink().q).toBe('"half');
  });

  it('applies the address when a page mounts, and nothing for an address with no link', () => {
    const apply = vi.fn();
    render(<Probe apply={apply} />);
    expect(apply).not.toHaveBeenCalled();

    window.history.replaceState(null, '', '/admin/app/users?q=ada');
    render(<Probe apply={apply} />);
    expect(apply).toHaveBeenCalledWith({ q: 'ada', hash: '' });
  });

  it('applies a link announced while the page is open, and stops after it unmounts', () => {
    const apply = vi.fn();
    const { unmount } = render(<Probe apply={apply} />);
    act(() => announceAdminDeepLink({ q: 'atlas', hash: '' }));
    expect(apply).toHaveBeenCalledWith({ q: 'atlas', hash: '' });

    act(() => announceAdminDeepLink({ q: '', hash: '' }));
    expect(apply).toHaveBeenCalledTimes(1);

    unmount();
    act(() => announceAdminDeepLink({ q: 'later', hash: '' }));
    expect(apply).toHaveBeenCalledTimes(1);
  });
});
