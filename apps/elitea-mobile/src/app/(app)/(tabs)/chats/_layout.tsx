import { Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { settingsAvatarOptions } from '@/features/home/HeaderAvatar';
import { notificationBellAction, useNotificationCount } from '@/features/notifications/NotificationBell';
import { headerActionOptions, largeTitleOptions } from '@/ui';

/**
 * The Chats tab: a large title (collapsing into the inline title; the pill under it names the
 * workspace host), the avatar that opens Settings in the leading slot, and the bell with its badge.
 * New chat is the "Message…" bar above the tabs; the project switcher is in the list's header.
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
          ...largeTitleOptions(design),
          ...settingsAvatarOptions,
          ...headerActionOptions([notificationBellAction(unseen)], design),
        }}
      />
    </Stack>
  );
}
