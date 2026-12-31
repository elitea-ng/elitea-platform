import { useSegments } from 'expo-router';
import { NativeTabs } from 'expo-router/native-tabs';

import { useDesign } from '@/design/DesignProvider';
import { unreadBadgeText, useUnreadChatCount } from '@/features/chats/useUnreadChatCount';
import { MessageAccessoryContent } from '@/features/messageBar/MessageAccessory';
import { MessageBarProvider } from '@/features/messageBar/MessageBarProvider';
import { bottomAccessoryAvailable, nativeTabsProps } from '@/ui';

/**
 * The signed-in tab bar: Home, Chats, Marketplace and Search (docs/screens.md §2, design-system
 * §4.12). Home is first, so it is where a signed-in launch lands. Settings is no tab: it opens
 * from the avatar at the top left of every tab (`/settings`, a screen of the signed-in stack).
 *
 * Search has `role="search"`: on iOS 26 the system draws it as its own round button at the right
 * of the bar and opens its field at the bottom, above the keyboard; elsewhere it is a normal tab.
 *
 * The "Message…" bar above the tabs is the bottom accessory on iOS 26 (drawn twice by the system,
 * so its state lives in `MessageBarProvider`, above this navigator) and a fixed bar in each tab's
 * screen elsewhere (`WithMessageBar`). The accessory is hidden while Search is the tab: its
 * field is open there, and the message line would stand over the keyboard.
 *
 * The set of tabs never changes: expo-router keys the native tab view by the visible trigger
 * names, so hiding a tab until the workspace's discovery document arrives (after launch) would
 * remount the bar and every tab's content. Marketplace therefore always has its tab, and its
 * screen says when the workspace (below client contract 1.3) does not offer it.
 * A thread, an agent page, Settings and the sheets are pushed on the stack above the tabs, so
 * the tab bar is not shown there. The bar's look (Liquid Glass on iOS 26, M3 navigation bar on
 * Android) and whether it minimises while a list scrolls are `nativeTabsProps`.
 */
export default function TabsLayout() {
  const { colors } = useDesign();
  const unread = unreadBadgeText(useUnreadChatCount());
  const accessory = bottomAccessoryAvailable();
  const onSearch = useSegments().includes('search');
  return (
    <MessageBarProvider>
      <NativeTabs {...nativeTabsProps(colors)} unstable_nativeProps={{ ios: { bottomAccessoryHidden: onSearch } }}>
        <NativeTabs.Trigger name="(home)">
          <NativeTabs.Trigger.Label>Home</NativeTabs.Trigger.Label>
          <NativeTabs.Trigger.Icon sf={{ default: 'house', selected: 'house.fill' }} md="home" />
        </NativeTabs.Trigger>
        <NativeTabs.Trigger name="chats">
          <NativeTabs.Trigger.Label>Chats</NativeTabs.Trigger.Label>
          <NativeTabs.Trigger.Icon sf={{ default: 'bubble.left.and.bubble.right', selected: 'bubble.left.and.bubble.right.fill' }} md="forum" />
          <NativeTabs.Trigger.Badge hidden={unread === undefined}>{unread}</NativeTabs.Trigger.Badge>
        </NativeTabs.Trigger>
        <NativeTabs.Trigger name="discover">
          <NativeTabs.Trigger.Label>Marketplace</NativeTabs.Trigger.Label>
          <NativeTabs.Trigger.Icon sf={{ default: 'sparkle.magnifyingglass', selected: 'sparkle.magnifyingglass' }} md="explore" />
        </NativeTabs.Trigger>
        <NativeTabs.Trigger name="search" role="search">
          <NativeTabs.Trigger.Label>Search</NativeTabs.Trigger.Label>
          <NativeTabs.Trigger.Icon sf="magnifyingglass" md="search" />
        </NativeTabs.Trigger>
        {accessory ? (
          <NativeTabs.BottomAccessory>
            <MessageAccessoryContent />
          </NativeTabs.BottomAccessory>
        ) : null}
      </NativeTabs>
    </MessageBarProvider>
  );
}
