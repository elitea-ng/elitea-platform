import type { ObjectId } from '@/api/ids';
import { useMemo, useState, type ReactElement } from 'react';
import { FlatList, Pressable, StyleSheet, type LayoutChangeEvent, type RefreshControlProps } from 'react-native';

import { SwipeActions, type RowAction } from '@/components/SwipeActions';
import type { SnippetPart } from '@/db/search';
import { useDesign } from '@/design/DesignProvider';
import { ActionMenu, type ActionMenuItem } from '@/features/chat/ActionMenu';
import { countNeedsYou, needsYouText, type ActivityGlyphKind } from '@/features/chats/activity';
import { ConversationRow, UNTITLED } from '@/features/chats/ConversationRow';
import type { WorkspaceExecutor } from '@/features/localWork/model';
import { CHAT_SECTION_TITLE, groupChatsByDate, type ChatSection } from '@/features/chats/sections';
import { ListSection, Text, uiPlatform } from '@/ui';

export interface ChatListItem {
  id: ObjectId;
  name: string | null | undefined;
  updated_at: string;
  /** The row's age text ("5m", "2d", "2026-09-28"). */
  age: string;
  /** Pinned in its project (client contract 1.4): the row goes to the Pinned section. */
  pinned?: boolean;
  /** A search hit in a message: the matched passage. */
  snippet?: readonly SnippetPart[] | null;
  /** The Local work list only: where the desktop thread runs now (the row's badge). */
  executor?: WorkspaceExecutor;
  /** A row of the Archived chats list (client contract 1.10): its archive action is Unarchive. */
  archived?: boolean;
  /** The Archived chats list: who archived it (`archived_by.name`), when the row carries it. */
  archivedBy?: string;
  /** Client contract 1.12: the activity glyph (null or absent: none). */
  activity?: ActivityGlyphKind | null;
  /** Client contract 1.12: an answer the user has not opened (the title is bold). */
  unread?: boolean;
  /** Client contract 1.12: the conversation waits for the user (counted in its section's header). */
  needsYou?: boolean;
}

/** What the rows can do; each is absent when it is not possible (an older server, the offline copy). */
export interface ChatRowActions {
  /** Deletes a conversation (asks first); resolves true when the row went away. */
  onDelete: ((row: ChatListItem) => Promise<boolean>) | null;
  /** Pins or unpins (client contract 1.4). */
  onTogglePin?: ((row: ChatListItem) => void) | null;
  /** Opens the rename sheet (client contract 1.4). */
  onRename?: ((row: ChatListItem) => void) | null;
  /** Archives, or (a row of the Archived chats list) unarchives (client contract 1.10, with the archive permission). */
  onToggleArchive?: ((row: ChatListItem) => void) | null;
  /** Forks the whole conversation into a new one and opens it (client contract 1.11; needs a connection). */
  onFork?: ((row: ChatListItem) => void) | null;
}

interface RowActionSet {
  pin: RowAction | null;
  rename: RowAction | null;
  archive: RowAction | null;
  fork: RowAction | null;
  remove: RowAction | null;
}

function rowActions(row: ChatListItem, actions: ChatRowActions | null): RowActionSet {
  const togglePin = actions?.onTogglePin ?? null;
  const rename = actions?.onRename ?? null;
  const toggleArchive = actions?.onToggleArchive ?? null;
  const fork = actions?.onFork ?? null;
  const remove = actions?.onDelete ?? null;
  return {
    pin: togglePin ? { name: 'pin', label: row.pinned ? 'Unpin' : 'Pin', icon: row.pinned ? 'unpin' : 'pin', run: () => togglePin(row) } : null,
    rename: rename ? { name: 'rename', label: 'Rename', icon: 'rename', run: () => rename(row) } : null,
    archive: toggleArchive
      ? { name: 'archive', label: row.archived ? 'Unarchive' : 'Archive', icon: row.archived ? 'unarchive' : 'archive', run: () => toggleArchive(row) }
      : null,
    fork: fork ? { name: 'fork', label: 'Fork', icon: 'fork', run: () => fork(row) } : null,
    remove: remove ? { name: 'delete', label: 'Delete', icon: 'delete', run: () => remove(row) } : null,
  };
}

/**
 * The Chats list (docs/screens.md §3): inset-grouped sections (Pinned, then by day: Today,
 * Yesterday, Previous 7 days, Earlier), or one Results section while searching. Row actions
 * follow design-system §4.11: on iOS the leading swipe toggles Pin and the trailing swipe
 * deletes (it asks first); Android has the trailing swipe only. Every action (Pin, Rename,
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
    () => (results ? (rows.length > 0 ? [{ key: 'results', title: CHAT_SECTION_TITLE.results, data: [...rows] }] : []) : groupChatsByDate(rows, now)),
    [rows, now, results],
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
  const menuItems: ActionMenuItem[] = [];
  if (menu) {
    const { pin, rename, archive, fork, remove } = rowActions(menu, rowsActions);
    const close = (run: () => unknown) => () => {
      setMenu(null);
      void run();
    };
    if (pin) menuItems.push({ key: 'pin', label: pin.label, icon: pin.icon, onPress: close(pin.run) });
    if (rename) menuItems.push({ key: 'rename', label: 'Rename', icon: 'rename', onPress: close(rename.run) });
    if (fork) menuItems.push({ key: 'fork', label: fork.label, icon: fork.icon, onPress: close(fork.run) });
    if (archive) menuItems.push({ key: 'archive', label: archive.label, icon: archive.icon, onPress: close(archive.run) });
    if (remove) menuItems.push({ key: 'delete', label: 'Delete', icon: 'delete', destructive: true, onPress: close(remove.run) });
  }
  const hasMenu = rowsActions !== null && (rowsActions.onDelete || rowsActions.onTogglePin || rowsActions.onRename || rowsActions.onToggleArchive || rowsActions.onFork);
  return (
    <>
      <FlatList<ChatSection<ChatListItem>>
        testID="chats-list"
        onLayout={onLayout}
        contentInsetAdjustmentBehavior="automatic"
        keyboardDismissMode="on-drag"
        keyboardShouldPersistTaps="handled"
        style={{ backgroundColor: colors.background }}
        contentContainerStyle={sections.length === 0 ? styles.grow : styles.list}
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
                    trailing={remove}
                    extra={[...(uiPlatform === 'ios' ? [] : pin ? [pin] : []), ...(rename ? [rename] : []), ...(fork ? [fork] : []), ...(archive ? [archive] : [])]}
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
      <ActionMenu visible={menu !== null} title={menu?.name || UNTITLED} items={menuItems} onClose={() => setMenu(null)} />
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
