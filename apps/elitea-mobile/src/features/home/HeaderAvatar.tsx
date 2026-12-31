import type { NativeStackNavigationOptions } from 'expo-router';
import { router } from 'expo-router';
import { Pressable, StyleSheet } from 'react-native';

import { useDesign } from '@/design/DesignProvider';
import { useSelfProfile } from '@/state/selfIdentity';
import { Avatar, hitTarget, ripple, uiPlatform } from '@/ui';

/** The spoken label of the avatar button: the user's name when it is known, and where it goes. */
export function avatarLabel(name: string | null): string {
  return name ? `${name}. Settings` : 'Settings';
}

/**
 * The user's avatar in the leading slot of a tab's navigation bar. It is the way into Settings,
 * which is no longer a tab (docs/screens.md §2).
 */
export function HeaderAvatar({ name, uri, onPress, testID = 'header-avatar' }: { name: string | null; uri: string | null; onPress: () => void; testID?: string }) {
  const design = useDesign();
  return (
    <Pressable
      testID={testID}
      accessibilityRole="button"
      accessibilityLabel={avatarLabel(name)}
      onPress={onPress}
      android_ripple={ripple(design, true)}
      hitSlop={4}
      style={({ pressed }) => [styles.headerAvatar, { minHeight: hitTarget(), minWidth: hitTarget() }, pressed && uiPlatform === 'ios' ? styles.pressed : null]}>
      <Avatar name={name ?? '?'} imageUri={uri} size={36} decorative />
    </Pressable>
  );
}

/** The avatar that opens Settings, reading the profile itself: the leading slot of every tab but Home (which draws its own bar). */
export function SettingsAvatar() {
  const profile = useSelfProfile();
  return <HeaderAvatar name={profile?.name ?? null} uri={null} onPress={openSettings} />;
}

export function openSettings() {
  router.push('/settings');
}

/** `headerLeft` for a design-gallery twin: a sample user, and `onPress` instead of the real Settings. */
export function sampleAvatarOptions(name: string, onPress: () => void): Pick<NativeStackNavigationOptions, 'headerLeft'> {
  return { headerLeft: () => <HeaderAvatar name={name} uri={null} onPress={onPress} /> };
}

/** `headerLeft` for a tab's stack screen: the avatar. */
export const settingsAvatarOptions: Pick<NativeStackNavigationOptions, 'headerLeft'> = { headerLeft: () => <SettingsAvatar /> };

const styles = StyleSheet.create({
  headerAvatar: { alignItems: 'center', justifyContent: 'center' },
  pressed: { opacity: 0.7 },
});
