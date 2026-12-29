/**
 * Profile is the Account block at the top of Preferences: one page, with Log
 * out in it, and `#account` scrolls to the block.
 */
import { screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ProfileAndPreferencesView } from './ProfileAndPreferences';

const account = <button type="button">Log out</button>;
const preferences = <p>theme and voice</p>;

afterEach(() => window.history.replaceState(null, '', '/'));

describe('ProfileAndPreferences', () => {
  it('has the Account block first, with Log out in it, then the preferences', () => {
    renderWithTheme(<ProfileAndPreferencesView account={account} preferences={preferences} />);
    const headings = screen.getAllByRole('heading', { level: 2 }).map((heading) => heading.textContent);
    expect(headings).toEqual(['Account', 'Preferences']);
    expect(screen.getByRole('region', { name: 'Account' })).toContainElement(screen.getByRole('button', { name: 'Log out' }));
    expect(screen.getByText('theme and voice')).toBeInTheDocument();
  });

  it('scrolls to the Account block for #account, and not otherwise', () => {
    const scroll = vi.fn();
    window.HTMLElement.prototype.scrollIntoView = scroll;
    renderWithTheme(<ProfileAndPreferencesView account={account} preferences={preferences} />);
    expect(scroll).not.toHaveBeenCalled();
    window.history.replaceState(null, '', '/#account');
    renderWithTheme(<ProfileAndPreferencesView account={account} preferences={preferences} />);
    expect(scroll).toHaveBeenCalledTimes(1);
    expect(scroll.mock.contexts[0]).toHaveAttribute('id', 'account');
  });
});
