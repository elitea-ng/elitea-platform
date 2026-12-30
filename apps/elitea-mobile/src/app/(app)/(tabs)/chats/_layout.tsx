import { Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { settingsAvatarOptions } from '@/features/home/HeaderAvatar';
import { notificationBellAction, useNotificationCount } from '@/features/notifications/NotificationBell';
import { headerActionOptions, untitledTabOptions } from '@/ui';

/**
 * The Chats tab: the avatar that opens Settings in the leading slot, the project switcher in the
 * middle (the screen sets it) and the bell with its badge. No title: the tab bar names the screen.
 * New chat is the "Message…" bar above the tabs.
 */
export default function ChatsTabLayout() {
  const design = useDesign();
  const unseen = useNotificationCount();
  return (
    <Stack>
      <Stack.Screen
        name="index"
        options={{
          title: 'Chats',
          ...untitledTabOptions(design),
          ...settingsAvatarOptions,
          ...headerActionOptions([notificationBellAction(unseen)], design),
        }}
      />
    </Stack>
  );
}
