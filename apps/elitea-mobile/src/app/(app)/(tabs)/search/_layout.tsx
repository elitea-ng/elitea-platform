import { Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { settingsAvatarOptions } from '@/features/home/HeaderAvatar';
import { notificationBellAction, useNotificationCount } from '@/features/notifications/NotificationBell';
import { headerActionOptions, largeTitleOptions } from '@/ui';

/**
 * The Search tab's stack. On iOS 26 the tab is the system search tab: its field is the header
 * search bar this stack's screen sets, drawn at the bottom above the keyboard. Elsewhere it is a
 * normal tab with the field in the bar.
 */
export default function SearchTabLayout() {
  const design = useDesign();
  const unseen = useNotificationCount();
  return (
    <Stack>
      <Stack.Screen
        name="index"
        options={{
          title: 'Search',
          ...largeTitleOptions(design),
          ...settingsAvatarOptions,
          ...headerActionOptions([notificationBellAction(unseen)], design),
        }}
      />
    </Stack>
  );
}
