/** The avatar of the profile card: the picture, or the initials on the colour of the name. */
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { profileAvatarColor } from '../../lib/avatarColor';
import { ProfileIdentity, type ProfileIdentityProps } from './ProfileIdentity';

const PROPS: ProfileIdentityProps = {
  name: 'Ada Lovelace',
  email: 'ada@example.com',
  avatar: '',
  userId: '7',
  lastLogin: '',
  isFetching: false,
};

describe('ProfileIdentity', () => {
  it('shows the initials on the colour of the name when there is no picture', () => {
    renderWithTheme(<ProfileIdentity {...PROPS} />);
    expect(screen.getByText('AL')).toHaveStyle({ backgroundColor: profileAvatarColor('Ada Lovelace') });
  });

  it('shows the picture when there is one', () => {
    renderWithTheme(<ProfileIdentity {...PROPS} avatar="/ada.png" />);
    expect(screen.getByRole('img', { name: 'Ada Lovelace' })).toHaveAttribute('src', '/ada.png');
    expect(screen.queryByText('AL')).not.toBeInTheDocument();
  });

  it('shows neither while the profile loads', () => {
    renderWithTheme(<ProfileIdentity {...PROPS} isFetching />);
    expect(screen.queryByText('AL')).not.toBeInTheDocument();
    expect(screen.queryByRole('img')).not.toBeInTheDocument();
  });
});
