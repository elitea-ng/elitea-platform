import type { NativeStackNavigationOptions } from 'expo-router';
import { useState } from 'react';
import { ActivityIndicator, Pressable, RefreshControl, ScrollView, StyleSheet, View, type NativeScrollEvent, type NativeSyntheticEvent } from 'react-native';

import { SwipeActions } from '@/components/SwipeActions';
import { OfflineNotice } from '@/components/OfflineNotice';
import type { Design } from '@/design/resolve';
import { useDesign } from '@/design/DesignProvider';
import { ChatRowMenu, hasRowActions, rowActions, type ChatListItem, type ChatRowActions } from '@/features/chats/chatRowActions';
import { UNTITLED } from '@/features/chats/ConversationRow';
import { notificationBellAction } from '@/features/notifications/NotificationBell';
import type { ActiveWorkspace } from '@/features/workspaces/activeWorkspace';
import { WorkspacePillView } from '@/features/workspaces/WorkspacePill';
import {
  ArrowButton,
  Avatar,
  Chip,
  ChipRow,
  EmptyState,
  GlassSurface,
  Icon,
  headerActionOptions,
  hitTarget,
  ripple,
  Text,
  uiPlatform,
  useLayoutMargin,
  type UiPlatform,
} from '@/ui';
import type { ObjectId } from '@/api/ids';

/** The first word of a profile name, for the greeting ("Alex Smith" → "Alex"). */
export function firstNameOf(name: string | null | undefined): string | null {
  const first = (name ?? '').trim().split(/\s+/)[0] ?? '';
  return first === '' ? null : first;
}

/** How many recent chats Home lists (docs/screens.md §2: "max 5"). */
export const HOME_RECENTS = 5;

/** The scroll distance (from rest) past which the greeting has gone and the bar shows the inline "Home". */
export const HOME_TITLE_AFTER = 96;

/** How far the content has to move before the bar gets its material (so nothing slides under a bare bar). */
export const HOME_MATERIAL_AFTER = 1;

/**
 * Where Home's header is: `rest` (transparent, no title), `scrolled` (the bar's ground behind
 * the avatar and bell, still no title) and `collapsed` (material and the inline "Home").
 */
export type HomeScroll = 'rest' | 'scrolled' | 'collapsed';

/**
 * Home's header state for a scroll event, measured from the resting offset. On iOS the scroll
 * view adjusts its insets automatically under the transparent bar, so at rest `contentOffset.y`
 * is minus the adjusted inset (status bar + bar, about -106 pt), while the event's `contentInset`
 * is the manual inset (0). `restInset` is that adjusted inset (the header height on iOS, 0 on
 * Android, where the content is padded instead); the larger of it and the reported inset wins.
 */
export function homeScrollState(
  { contentOffset, contentInset }: Pick<NativeScrollEvent, 'contentOffset'> & { contentInset?: Partial<NativeScrollEvent['contentInset']> },
  restInset = 0,
): HomeScroll {
  const moved = contentOffset.y + Math.max(restInset, contentInset?.top ?? 0);
  if (moved > HOME_TITLE_AFTER) return 'collapsed';
  if (moved > HOME_MATERIAL_AFTER) return 'scrolled';
  return 'rest';
}

/** The room between the avatar and the bell for the switcher, on a window of this width; a tablet's stays a pill. */
export function homeTitleWidth(windowWidth: number): number {
  return Math.min(320, Math.max(120, windowWidth - 2 * 80));
}

/**
 * Home's navigation bar (§4.1): transparent over the gradient, the user's avatar leading (opens
 * Settings), the workspace switcher in the middle, and the bell with its badge trailing (a native SF Symbol bar button with the system
 * badge on iOS 26, a 48 dp action with an in-frame badge on Android). At accessibility text sizes
 * the switcher does not fit the bar: it stands above the greeting, and the inline title "Home"
 * appears once the greeting has scrolled away. The bar's material comes as soon as the content moves.
 */
export function homeHeaderOptions(
  design: Pick<Design, 'colors'>,
  {
    collapsed,
    scrolled = collapsed,
    userName,
    avatarUri,
    unseen,
    onBell,
    onAvatar,
    workspace = null,
    project = null,
    onWorkspace,
    titleMaxWidth,
  }: { collapsed: boolean; /** The content has moved off rest: the bar gets its material. Defaults to `collapsed`. */ scrolled?: boolean; userName: string | null; avatarUri: string | null; unseen: number; onBell: () => void; onAvatar: () => void; /** The switcher in the middle of the bar; null: the inline "Home" instead. */ workspace?: ActiveWorkspace | null; project?: string | null; onWorkspace?: () => void; titleMaxWidth?: number },
  on: UiPlatform = uiPlatform,
): NativeStackNavigationOptions {
  return {
    title: 'Home',
    headerTitleAlign: 'center',
    headerTitle: workspace
      ? () => (
          <WorkspacePillView
            inBar
            maxWidth={titleMaxWidth}
            origin={workspace.origin}
            image={workspace.logoMark}
            brand={workspace.brand}
            name={workspace.name}
            project={project}
            onPress={onWorkspace}
          />
        )
      : collapsed
        ? 'Home'
        : '',
    headerTransparent: true,
    headerShadowVisible: false,
    headerLargeTitle: false,
    // The app's own ground, not the system's grey material: that reads as a block on a dark workspace.
    headerStyle: { backgroundColor: scrolled || collapsed ? design.colors.background : 'transparent' },
    headerTitleStyle: { color: design.colors.textPrimary },
    headerLeft: () => <HeaderAvatar name={userName} uri={avatarUri} onPress={onAvatar} />,
    ...headerActionOptions([{ ...notificationBellAction(unseen), onPress: onBell }], design, on),
  };
}

function HeaderAvatar({ name, uri, onPress }: { name: string | null; uri: string | null; onPress: () => void }) {
  const design = useDesign();
  return (
    <Pressable
      testID="home-avatar"
      accessibilityRole="button"
      accessibilityLabel={name ? `${name}. Settings` : 'Settings'}
      onPress={onPress}
      android_ripple={ripple(design, true)}
      hitSlop={4}
      style={({ pressed }) => [styles.headerAvatar, { minHeight: hitTarget(), minWidth: hitTarget() }, pressed && uiPlatform === 'ios' ? styles.pressed : null]}>
      <Avatar name={name ?? '?'} imageUri={uri} size={36} decorative />
    </Pressable>
  );
}

export interface HomeViewProps {
  firstName: string | null;
  workspace: ActiveWorkspace | null;
  /** The selected project's name ("My project", "Marketing"); shown in the workspace pill. */
  project: string | null;
  onWorkspace: () => void;
  offline: boolean;
  /**
   * The account has no usable project in this workspace (none, or all suspended): Home explains
   * that instead of offering cards that would all end at "No project selected" (F1).
   */
  noProject?: boolean;
  /** Null while loading. */
  recents: readonly ChatListItem[] | null;
  /** What a recent chat can do by swipe and long press: as on the Chats tab. */
  actions?: ChatRowActions | null;
  recentsFailed: boolean;
  onRetry: () => void;
  onOpenChat: (id: ObjectId) => void;
  onSeeAll: () => void;
  onNewChat: () => void;
  onDiscover: () => void;
  /** Dictation into a new chat; null where the device cannot dictate on-device. */
  onVoice: (() => void) | null;
  onAttachPhoto: () => void;
  onAttachFile: () => void;
  refreshing: boolean;
  onRefresh: () => void;
  /** Android: the transparent top app bar's height (iOS adjusts the scroll insets itself). */
  topInset?: number;
  /** iOS: the inset the system adds under the transparent bar (the header height); 0 on Android. */
  scrollRestInset?: number;
  onScrollState?: (state: HomeScroll) => void;
}

/**
 * Home (docs/screens.md §2, the reference board's assistant home): the workspace pill (host
 * always visible, the project by name), the greeting with the user's first name in the accent,
 * one "Message…" entry that opens New chat (keyboard ready), a chip row (dictate, photo, file,
 * Marketplace) and the five most recent chats. On the pastel gradient; at accessibility sizes the
 * chips wrap. No composer here: New chat has it.
 */
export function HomeView({
  firstName,
  workspace,
  project,
  onWorkspace,
  offline,
  noProject = false,
  recents,
  actions = null,
  recentsFailed,
  onRetry,
  onOpenChat,
  onSeeAll,
  onNewChat,
  onDiscover,
  onVoice,
  onAttachPhoto,
  onAttachFile,
  refreshing,
  onRefresh,
  topInset = 0,
  scrollRestInset = 0,
  onScrollState,
}: HomeViewProps) {
  const design = useDesign();
  const { colors } = design;
  const margin = useLayoutMargin();
  const [menu, setMenu] = useState<ChatListItem | null>(null);
  const onScroll = onScrollState
    ? (event: NativeSyntheticEvent<NativeScrollEvent>) => onScrollState(homeScrollState(event.nativeEvent, scrollRestInset))
    : undefined;
  return (
    <ScrollView
      testID="home"
      contentInsetAdjustmentBehavior="automatic"
      onScroll={onScroll}
      scrollEventThrottle={32}
      style={styles.flex}
      contentContainerStyle={[styles.content, { paddingTop: topInset + 4 }]}
      refreshControl={<RefreshControl refreshing={refreshing} onRefresh={onRefresh} tintColor={colors.accent} progressViewOffset={topInset} />}>
      {/* In the bar (`homeHeaderOptions`), except at accessibility sizes: the bar cannot grow with the text. */}
      {workspace && design.accessibilityLayout ? (
        <WorkspacePillView
          origin={workspace.origin}
          image={workspace.logoMark}
          brand={workspace.brand}
          name={workspace.name}
          project={project}
          onPress={onWorkspace}
        />
      ) : null}
      <OfflineNotice visible={offline} />

      <View style={[styles.section, { paddingHorizontal: margin }]}>
        {/* One node for VoiceOver; the accent is not the only signal (the words are the same). */}
        <Text variant="display" accessibilityRole="header" testID="home-greeting">
          {firstName ? (
            <>
              Hello, <Text variant="display" tone="accent">{firstName}</Text>
            </>
          ) : (
            'Hello'
          )}
          {'\n'}
          <Text variant="display">What can I help with?</Text>
        </Text>

        {noProject ? null : (
          <>
            <Pressable
              testID="home-message"
              accessibilityRole="button"
              accessibilityLabel="Message"
              accessibilityHint="Opens a new chat with the keyboard ready"
              onPress={onNewChat}
              android_ripple={ripple(design)}
              style={({ pressed }) => (pressed && uiPlatform === 'ios' ? styles.pressed : null)}>
              <GlassSurface radius={design.radius.composer} style={[styles.message, { minHeight: Math.max(56, hitTarget()) }]}>
                <Icon name="newChat" size={20} tone="secondary" />
                <Text variant="body" tone="secondary" style={styles.flex}>
                  Message…
                </Text>
              </GlassSurface>
            </Pressable>

            <ChipRow>
              {onVoice ? <Chip label="Dictate" icon="mic" iconOnly onPress={onVoice} /> : null}
              <Chip label="Ask about a photo" icon="image" iconOnly onPress={onAttachPhoto} />
              <Chip label="Ask about a file" icon="attach" iconOnly onPress={onAttachFile} />
              <Chip label="Marketplace" icon="discover" onPress={onDiscover} />
            </ChipRow>
          </>
        )}
      </View>

      {noProject ? (
        <EmptyState
          mark="small"
          title="No active project"
          body="Your account has no active project in this workspace. Ask your workspace admin to add you to one, or switch workspace."
        />
      ) : (
        <View style={[styles.section, { paddingHorizontal: margin }]}>
          <View style={styles.recentsHeader}>
            <Text variant="title3" heading>
              Recent chats
            </Text>
            {recents && recents.length > 0 ? (
              <Pressable
                testID="home-see-all"
                accessibilityRole="button"
                accessibilityLabel="See all chats"
                onPress={onSeeAll}
                hitSlop={8}
                style={({ pressed }) => [{ minHeight: hitTarget(), justifyContent: 'center' }, pressed ? styles.pressed : null]}>
                <Text variant="subheadline" tone="accent" emphasized>
                  See all
                </Text>
              </Pressable>
            ) : null}
          </View>
          {recents === null ? (
            <ActivityIndicator color={colors.accent} style={styles.loading} />
          ) : recentsFailed && recents.length === 0 ? (
            <EmptyState mark="none" title="Couldn't load your chats" body="Check your connection and try again." action={{ title: 'Try again', onPress: onRetry }} />
          ) : recents.length === 0 ? (
            // No action of its own (EH-4): the Message entry and the chips above already start one, and a
            // button this low sat under the floating tab bar at rest.
            <EmptyState mark="small" title="Ask me anything" body="Your chats show up here. Start one with Message or your voice." />
          ) : (
            <View style={styles.recents}>
              {recents.slice(0, HOME_RECENTS).map((chat) => (
                <RecentRow key={chat.id} chat={chat} actions={actions} onPress={() => onOpenChat(chat.id)} onMenu={() => setMenu(chat)} />
              ))}
            </View>
          )}
        </View>
      )}
      <ChatRowMenu row={menu} actions={actions} onClose={() => setMenu(null)} />
    </ScrollView>
  );
}

/** A "Recent chats" row (§4.4): glass, radius 16, a chat tile, the title and age, the arrow (visual); the Chats tab's swipe and long press. */
function RecentRow({ chat, actions, onPress, onMenu }: { chat: ChatListItem; actions: ChatRowActions | null; onPress: () => void; onMenu: () => void }) {
  const design = useDesign();
  const title = chat.name || UNTITLED;
  const { pin, rename, archive, fork, remove } = rowActions(chat, actions);
  const ios = uiPlatform === 'ios';
  return (
    <SwipeActions
      radius={design.radius.listRow}
      trailingPrimary={archive}
      trailing={ios || archive === null ? remove : null}
      extra={[pin, rename, fork, !ios && archive !== null ? remove : null].filter((a) => a !== null)}>
      {(a11y) => (
    <Pressable
      testID={`home-recent-${chat.id}`}
      accessibilityRole="button"
      accessibilityLabel={`${title}, ${chat.age}`}
      accessibilityHint="Opens the chat"
      accessibilityActions={a11y.accessibilityActions}
      onAccessibilityAction={a11y.onAccessibilityAction}
      accessibilityState={a11y.accessibilityState}
      onPress={onPress}
      onLongPress={hasRowActions(actions) ? onMenu : undefined}
      android_ripple={ripple(design)}
      style={({ pressed }) => (pressed && uiPlatform === 'ios' ? styles.pressed : null)}>
      <GlassSurface radius={design.radius.listRow} style={[styles.recent, { minHeight: Math.max(64, hitTarget()) }]}>
        <View
          accessible={false}
          importantForAccessibility="no-hide-descendants"
          style={[styles.recentTile, { backgroundColor: design.colors.accentSoft }]}>
          <Text variant="headline" color={design.colors.accentSoftOn} maxFontSizeMultiplier={1}>
            {Array.from(title)[0]?.toUpperCase() ?? '·'}
          </Text>
        </View>
        <View style={styles.recentText}>
          <Text variant="headline" numberOfLines={design.accessibilityLayout ? 3 : 1}>
            {title}
          </Text>
          <Text variant="footnote" tone="secondary">
            {chat.age}
          </Text>
        </View>
        <ArrowButton size={36} />
      </GlassSurface>
    </Pressable>
      )}
    </SwipeActions>
  );
}

const styles = StyleSheet.create({
  flex: { flex: 1 },
  content: { paddingBottom: 32, gap: 20 },
  section: { gap: 16 },
  message: { flexDirection: 'row', alignItems: 'center', gap: 10, paddingHorizontal: 16, paddingVertical: 12 },
  recentsHeader: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 12 },
  recents: { gap: 10 },
  recent: { flexDirection: 'row', alignItems: 'center', gap: 12, paddingHorizontal: 14, paddingVertical: 12 },
  recentTile: { width: 36, height: 36, borderRadius: 18, alignItems: 'center', justifyContent: 'center' },
  recentText: { flex: 1, gap: 2 },
  headerAvatar: { alignItems: 'center', justifyContent: 'center' },
  loading: { padding: 24 },
  pressed: { opacity: 0.7 },
});
