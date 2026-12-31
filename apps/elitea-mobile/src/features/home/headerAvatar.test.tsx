import { fireEvent, render, screen } from '@testing-library/react-native';

import { avatarLabel, HeaderAvatar, openSettings } from '@/features/home/HeaderAvatar';

const mockPush = jest.fn();
jest.mock('expo-router', () => ({ router: { push: (...args: unknown[]) => mockPush(...args) } }));
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

describe('the avatar that opens Settings (on every tab)', () => {
  it('says whose it is and where it goes, and works without a name', async () => {
    expect(avatarLabel('Alex Morgan')).toBe('Alex Morgan. Settings');
    expect(avatarLabel(null)).toBe('Settings');
    const onPress = jest.fn();
    await render(<HeaderAvatar name="Alex Morgan" uri={null} onPress={onPress} />);
    await fireEvent.press(screen.getByRole('button', { name: 'Alex Morgan. Settings' }));
    expect(onPress).toHaveBeenCalledTimes(1);
  });

  it('opens Settings as a screen on the stack, so it has a Back button', () => {
    openSettings();
    expect(mockPush).toHaveBeenCalledWith('/settings');
  });
});
