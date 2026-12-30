import { Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { settingsAvatarOptions } from '@/features/home/HeaderAvatar';
import { untitledTabOptions } from '@/ui';

/** The Marketplace tab: the avatar that opens Settings in the leading slot. No title: the tab bar names the screen. */
export default function DiscoverTabLayout() {
  const design = useDesign();
  return (
    <Stack>
      <Stack.Screen name="index" options={{ title: 'Marketplace', ...untitledTabOptions(design), ...settingsAvatarOptions }} />
    </Stack>
  );
}
