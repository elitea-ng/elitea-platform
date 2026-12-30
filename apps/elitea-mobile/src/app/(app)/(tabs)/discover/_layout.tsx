import { Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { settingsAvatarOptions } from '@/features/home/HeaderAvatar';
import { largeTitleOptions } from '@/ui';

/** The Marketplace tab: a large title and the avatar that opens Settings in the leading slot. */
export default function DiscoverTabLayout() {
  const design = useDesign();
  return (
    <Stack>
      <Stack.Screen name="index" options={{ title: 'Marketplace', ...largeTitleOptions(design), ...settingsAvatarOptions }} />
    </Stack>
  );
}
