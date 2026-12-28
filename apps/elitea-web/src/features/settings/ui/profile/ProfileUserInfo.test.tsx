/** The avatar of the user card: the picture, or the initials on the colour of the name. */
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { profileAvatarColor } from '../../lib/avatarColor';
import { ProfileUserInfo } from './ProfileUserInfo';

const PROPS = { name: 'Ada Lovelace', avatar: '', email: 'ada@example.com', isFetching: false };

describe('ProfileUserInfo', () => {
  it('shows the initials on the colour of the name when there is no picture', () => {
    renderWithTheme(<ProfileUserInfo {...PROPS} />);
    expect(screen.getByText('AL')).toHaveStyle({ backgroundColor: profileAvatarColor('Ada Lovelace') });
  });

  it('shows the picture when there is one', () => {
    renderWithTheme(<ProfileUserInfo {...PROPS} avatar="/ada.png" />);
    expect(screen.getByRole('img', { name: 'Ada Lovelace' })).toHaveAttribute('src', '/ada.png');
    expect(screen.queryByText('AL')).not.toBeInTheDocument();
  });

  it('shows no name while the profile loads', () => {
    renderWithTheme(<ProfileUserInfo {...PROPS} isFetching />);
    expect(screen.queryByText('Ada Lovelace')).not.toBeInTheDocument();
  });
});
