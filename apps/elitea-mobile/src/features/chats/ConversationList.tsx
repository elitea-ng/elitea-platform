import type { ObjectId } from '@/api/ids';
import { useMemo, useState, type ReactElement } from 'react';
import { FlatList, Pressable, StyleSheet, type LayoutChangeEvent, type RefreshControlProps } from 'react-native';

import { SwipeActions } from '@/components/SwipeActions';
import { useDesign } from '@/design/DesignProvider';
import { countNeedsYou, needsYouText } from '@/features/chats/activity';
import { ChatRowMenu, hasRowActions, rowActions, type ChatListItem, type ChatRowActions } from '@/features/chats/chatRowActions';
import { ConversationRow } from '@/features/chats/ConversationRow';
import { CHAT_SECTION_TITLE, groupChatsByDate, type ChatSection } from '@/features/chats/sections';
import { ListSection, Text, uiPlatform } from '@/ui';

export type { ChatListItem, ChatRowActions } from '@/features/chats/chatRowActions';

/**
 * The Chats list (docs/screens.md §3): inset-grouped sections (Pinned, then by day: Today,
 * Yesterday, Previous 7 days, Earlier), or one Results section while searching. Row actions
 * follow design-system §4.11: on iOS the leading swipe toggles Pin and the trailing swipe shows
 * Archive and Delete (a full swipe archives; Delete asks first); Android has one trailing swipe. Every action (Pin, Rename,
 * Delete, Archive from client contract 1.10, Fork from 1.11) is also in the row's long-press menu and in
 * its accessibility actions. The Chats
 * tab and its `__DEV__` preview both render this (D2).
 */
export function ConversationList({
  rows,
  now,
  onOpen,
  actions,
  onDelete,
  results = false,
  resultsTitle,
  bottomInset = 0,
  header,
  empty,
  footer,
  refreshControl,
  onEndReached,
  selectedId = null,
  opensInPlace = false,
  onLayout,
  busyId = null,
  busyText,
}: {
  rows: readonly ChatListItem[];
  now?: number;
  onOpen: (row: ChatListItem) => void;
  actions?: ChatRowActions | null;
  /** Shorthand for `actions={{ onDelete }}`. */
  onDelete?: ((row: ChatListItem) => Promise<boolean>) | null;
  /** Search results: one flat section, in the given order. */
  results?: boolean;
  /** The results section's title (default "Results"); the search tab says "Chats" over the chats it found. */
  resultsTitle?: string;
  /** Room at the end of the list for the bars over it (iOS 26's "Message…" accessory); see `bottomBarsClearance`. */
  bottomInset?: number;
  header?: ReactElement;
  empty: ReactElement;
  footer?: ReactElement;
  refreshControl?: ReactElement<RefreshControlProps>;
  onEndReached?: () => void;
  /** The chat open beside the list (regular width, issue #15): its row is highlighted. */
  selectedId?: ObjectId | null;
  /** A tap opens the chat beside the list rather than navigating: no disclosure chevrons. */
  opensInPlace?: boolean;
  onLayout?: (event: LayoutChangeEvent) => void;
  /** The row an action is running on (a fork waiting on the server): drawn and read as busy. */
  busyId?: ObjectId | null;
  /** What the busy row says instead of its age ("Forking…"). */
  busyText?: string;
}) {
  const { colors, space } = useDesign();
  const rowsActions: ChatRowActions | null = actions ?? (onDelete !== undefined ? { onDelete } : null);
  const sections = useMemo<ChatSection<ChatListItem>[]>(
    () => (results ? (rows.length > 0 ? [{ key: 'results', title: resultsTitle ?? CHAT_SECTION_TITLE.results, data: [...rows] }] : []) : groupChatsByDate(rows, now)),
    [rows, now, results, resultsTitle],
  );
  const [menu, setMenu] = useState<ChatListItem | null>(null);
  // The section that shows only its chats that need the user (issue 3915).
  const [needsYouOnly, setNeedsYouOnly] = useState<string | null>(null);
  // The filtered section's last waiting chat answered: the filter ends, so a later one does not bring it back.
  if (needsYouOnly !== null && !sections.some((section) => section.key === needsYouOnly && countNeedsYou(section.data) > 0)) setNeedsYouOnly(null);
  const showNeedsYou = (key: string, waiting: readonly ChatListItem[], filtered: boolean) => {
    const [only] = waiting;
    if (filtered) setNeedsYouOnly(null);
    else if (waiting.length === 1 && only) onOpen(only);
    else setNeedsYouOnly(key);
  };
  const hasMenu = hasRowActions(rowsActions);
  return (
    <>
      <FlatList<ChatSection<ChatListItem>>
        testID="chats-list"
        onLayout={onLayout}
        contentInsetAdjustmentBehavior="automatic"
        keyboardDismissMode="on-drag"
        keyboardShouldPersistTaps="handled"
        style={{ backgroundColor: colors.background }}
        contentContainerStyle={[sections.length === 0 ? styles.grow : styles.list, bottomInset > 0 ? { paddingBottom: 24 + bottomInset } : null]}
        data={sections}
        extraData={needsYouOnly}
        keyExtractor={(section) => section.key}
        refreshControl={refreshControl}
        ListHeaderComponent={header}
        ListEmptyComponent={empty}
        ListFooterComponent={footer}
        onEndReachedThreshold={0.5}
        onEndReached={onEndReached}
        renderItem={({ item: section }) => {
          const waiting = section.data.filter((row) => row.needsYou === true);
          const filtered = needsYouOnly === section.key && waiting.length > 0;
          return (
            <ListSection
              title={section.title}
              accessory={sectionAccessory(waiting.length, filtered, () => showNeedsYou(section.key, waiting, filtered))}
              footer={filtered ? NEEDS_YOU_FILTER_NOTE : undefined}
              style={[styles.section, { marginHorizontal: space.screenGutterCompact }]}>
              {(filtered ? waiting : section.data).map((row) => {
                const { pin, rename, archive, fork, remove } = rowActions(row, rowsActions);
                return (
                  <SwipeActions
                    key={row.id}
                    // HIG: the leading swipe is a toggle (Pin); Material 3 has none (§4.11).
                    leading={uiPlatform === 'ios' ? pin : null}
                    // Android offers one action, the milder one that is possible (§4.11).
                    trailingPrimary={archive}
                    trailing={uiPlatform === 'ios' || archive === null ? remove : null}
                    extra={[uiPlatform === 'ios' ? null : pin, rename, fork, uiPlatform !== 'ios' && archive !== null ? remove : null].filter((a) => a !== null)}
                    testID={`chat-${row.id}`}>
                    {(a11y) => (
                      <ConversationRow
                        title={row.name}
                        age={row.age}
                        pinned={row.pinned === true}
                        snippet={row.snippet}
                        executor={row.executor}
                        onPress={() => onOpen(row)}
                        onLongPress={hasMenu ? () => setMenu(row) : undefined}
                        a11y={a11y}
                        archivedBy={row.archivedBy}
                        activity={row.activity}
                        unread={row.unread === true}
                        busy={busyId === row.id}
                        busyText={busyText}
                        current={selectedId === row.id}
                        chevron={opensInPlace ? false : undefined}
                      />
                    )}
                  </SwipeActions>
                );
              })}
            </ListSection>
          );
        }}
      />
      <ChatRowMenu row={menu} actions={rowsActions} onClose={() => setMenu(null)} />
    </>
  );
}

/** Under a section that shows only its chats that need the user. */
const NEEDS_YOU_FILTER_NOTE = 'Only the chats that need you. Tap the count again to show all.';

/**
 * A section header's accessory: its "N needs you" (client contract 1.12), or none at zero. Never
 * an element that draws nothing: any accessory moves the header to its two-part layout.
 */
function sectionAccessory(count: number, filtered: boolean, onPress: () => void): ReactElement | undefined {
  return count > 0 ? <NeedsYouCount count={count} filtered={filtered} onPress={onPress} /> : undefined;
}

/**
 * A section header's "N needs you", in the warning colour. A tap finds those chats (issue 3915):
 * one opens; more show only them, until tapped again.
 */
function NeedsYouCount({ count, filtered, onPress }: { count: number; filtered: boolean; onPress: () => void }) {
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      accessibilityState={{ checked: filtered }}
      accessibilityHint={filtered ? 'Shows all the chats' : count === 1 ? 'Opens the chat' : 'Shows only these chats'}
      hitSlop={8}
      testID="section-needs-you-button">
      <Text variant="footnote" tone="warning" emphasized testID="section-needs-you">
        {needsYouText(count)}
      </Text>
    </Pressable>
  );
}

const styles = StyleSheet.create({
  grow: { flexGrow: 1 },
  list: { paddingBottom: 24 },
  section: { marginBottom: 20 },
});
