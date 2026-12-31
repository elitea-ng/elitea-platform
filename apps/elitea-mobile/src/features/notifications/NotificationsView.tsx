import { useMemo, type ReactElement } from 'react';
import { ActivityIndicator, FlatList, Pressable, ScrollView, StyleSheet, View, type RefreshControlProps } from 'react-native';

import type { Notification } from '@/api/queries/notifications';
import { SwipeToDelete, type SwipeRowA11y } from '@/components/SwipeToDelete';
import { useDesign } from '@/design/DesignProvider';
import { groupChatsByDate } from '@/features/chats/sections';
import { groupNotifications, type InboxGroup } from '@/features/notifications/notificationGroups';
import { describeNotification, notificationLabel, type FilterOption, type NotificationFilter, type NotificationTarget } from '@/features/notifications/notificationModel';
import { Button, Chip, EmptyState, hitTarget, Icon, IconTile, ListSection, pressedOverlay, ripple, Text, uiPlatform, useLayoutMargin } from '@/ui';
import type { ObjectId } from '@/api/ids';

/** What the inbox needs of one notification. */
export interface InboxRow {
  id: ObjectId;
  event_type: string;
  meta: Notification['meta'];
  is_seen: boolean;
  created_at: string;
  /** Its age as shown ("5m", "2d"). */
  age: string;
}

export interface NotificationsViewProps {
  rows: readonly InboxRow[];
  /** "Today", "Yesterday" and so on are counted from this (tests and previews fix it). */
  now?: number;
  status: 'loading' | 'error' | 'ready';
  filters: readonly FilterOption[];
  filter: NotificationFilter;
  onFilter: (next: NotificationFilter) => void;
  /** Opens what a row names: a conversation or a security signal; null: the row names nothing, the tap only marks it as read. */
  onOpen: (group: InboxGroup, target: NotificationTarget | null) => void;
  /** Dismisses a row, with all the notifications it stands for (client contract 1.3, live list only); null: rows cannot be swiped. */
  onDismiss: ((group: InboxGroup) => Promise<boolean>) | null;
  /** "Mark all as read" and "Clear all" above the list; null hides one. */
  onMarkAllRead?: (() => void) | null;
  onClearAll?: (() => void) | null;
  onRetry: () => void;
  /** Above the list (the offline notice). */
  header?: ReactElement;
  refreshControl?: ReactElement<RefreshControlProps>;
}

/**
 * The notifications inbox (docs/screens.md §7): inset-grouped sections by local day (Today,
 * Yesterday, Previous 7 days, Earlier), each row with its type symbol in a tinted circle, the
 * title (emphasized while unread, with an accent dot AND "unread" in its label, never colour
 * alone), the server's one-line detail and the age. A row that opens a conversation has the
 * link role and a chevron; one that does not is a button while it is unread (a tap marks it as
 * read) and has no press state at all once read (X12). Swipe left
 * dismisses (also the row's accessibility action). Type filter chips sit above the list.
 * "Mark all as read" and "Clear all" are text buttons above the list. Equal notifications share one
 * row with their number (`groupNotifications`). The route and the
 * `__DEV__` preview both render this (D2).
 */
export function NotificationsView({
  rows,
  now,
  status,
  filters,
  filter,
  onFilter,
  onOpen,
  onDismiss,
  onMarkAllRead = null,
  onClearAll = null,
  onRetry,
  header,
  refreshControl,
}: NotificationsViewProps) {
  const { colors } = useDesign();
  const margin = useLayoutMargin();
  const sections = useMemo(
    () =>
      groupChatsByDate(
        groupNotifications(rows).map((group) => ({ group, updated_at: group.latest.created_at })),
        now,
      ),
    [rows, now],
  );

  const chips =
    filters.length > 0 ? (
      <ScrollView
        testID="notification-filters"
        horizontal
        showsHorizontalScrollIndicator={false}
        // A ScrollView grows by default: without this the chip bar takes half the screen.
        style={styles.chipBar}
        contentContainerStyle={[styles.chips, { paddingHorizontal: margin }]}
        accessibilityRole="tablist">
        {filters.map((option) => (
          <Chip
            key={option.value}
            testID={`filter-${option.value}`}
            accessibilityRole="tab"
            label={option.label}
            accessibilityLabel={`${option.label}, ${option.count}`}
            selected={option.value === filter}
            onPress={() => onFilter(option.value)}
          />
        ))}
      </ScrollView>
    ) : null;

  const empty =
    status === 'loading' ? (
      <ActivityIndicator style={styles.loading} color={colors.accent} />
    ) : status === 'error' ? (
      <EmptyState
        mark="none"
        title="Couldn't load notifications"
        body="Check your connection and try again."
        action={{ title: 'Try again', onPress: onRetry }}
      />
    ) : filter !== 'all' ? (
      <EmptyState mark="none" title="Nothing of this kind" body="Choose All to see every notification." />
    ) : (
      <EmptyState mark="small" title="You're all caught up" body="Mentions and updates from your workspace appear here." />
    );

  return (
    <FlatList
      testID="notifications-list"
      contentInsetAdjustmentBehavior="automatic"
      style={{ backgroundColor: colors.background }}
      contentContainerStyle={sections.length === 0 ? styles.grow : styles.list}
      data={status === 'ready' ? sections : []}
      keyExtractor={(section) => section.key}
      refreshControl={refreshControl}
      ListHeaderComponent={
        <>
          {header}
          {chips}
          {onMarkAllRead || onClearAll ? (
            <View style={[styles.bulk, { paddingHorizontal: margin }]}>
              {onMarkAllRead ? <Button title="Mark all as read" variant="plain" size="small" onPress={onMarkAllRead} testID="notifications-mark-all" /> : null}
              <View style={styles.flex} />
              {onClearAll ? <Button title="Clear all" variant="destructivePlain" size="small" onPress={onClearAll} testID="notifications-clear-all" /> : null}
            </View>
          ) : null}
        </>
      }
      ListEmptyComponent={empty}
      renderItem={({ item: section }) => (
        <ListSection title={section.title} style={[styles.section, { marginHorizontal: margin }]}>
          {section.data.map(({ group }) => (
            <SwipeToDelete key={group.latest.id} actionLabel="Dismiss" onDelete={onDismiss ? () => onDismiss(group) : null} testID={`notification-${group.latest.id}`}>
              {(a11y) => (
                <NotificationRow row={group.latest} count={group.rows.length} a11y={a11y} onOpen={(_, target) => onOpen(group, target)} />
              )}
            </SwipeToDelete>
          ))}
        </ListSection>
      )}
    />
  );
}

/** One inbox row; see `NotificationsView`. */
export function NotificationRow({ row, count = 1, a11y, onOpen }: { row: InboxRow; count?: number; a11y?: SwipeRowA11y; onOpen: (row: InboxRow, target: NotificationTarget | null) => void }) {
  const design = useDesign();
  const { colors } = design;
  const view = describeNotification(row);
  const unread = !row.is_seen;
  const ref = view.target;
  const label = notificationLabel(view, row.age, unread, count);
  const leading = (
    <View style={styles.leading}>
      <View style={[styles.dot, { backgroundColor: unread ? colors.dot : 'transparent' }]} />
      <IconTile icon={view.icon} size={36} tone={view.icon === 'mention' ? 'accent' : 'secondary'} />
    </View>
  );
  const chevron = ref !== null && uiPlatform === 'ios' ? <Icon name="chevronRight" size={14} tone="tertiary" weight="semibold" /> : null;
  const age = (
    <Text variant="footnote" tone="secondary">
      {row.age}
    </Text>
  );
  const title = (
    <Text variant="body" emphasized={unread} numberOfLines={design.accessibilityLayout ? undefined : 2}>
      {view.title}
      {count > 1 ? ` (${count})` : ''}
    </Text>
  );
  const detail = view.detail ? (
    <Text variant="footnote" tone="secondary" numberOfLines={design.accessibilityLayout ? undefined : 2}>
      {view.detail}
    </Text>
  ) : null;
  const pressedStyle = (pressed: boolean) => ({ minHeight: Math.max(hitTarget(), 60), backgroundColor: pressed ? pressedOverlay(design) : undefined });
  // At accessibility sizes the row stacks (S2): the symbol, the age and the chevron on one line,
  // then the title and the detail across the full width, so a title never wraps word by word
  // in a column squeezed by the trailing items.
  const body = (pressed: boolean) =>
    design.accessibilityLayout ? (
      <View testID={`notification-${row.id}-body`} style={[styles.stacked, pressedStyle(pressed)]}>
        <View style={styles.stackedTop}>
          {leading}
          <View style={styles.flex} />
          {age}
          {chevron}
        </View>
        {title}
        {detail}
      </View>
    ) : (
      <View testID={`notification-${row.id}-body`} style={[styles.row, pressedStyle(pressed)]}>
        {leading}
        <View style={styles.text}>
          {title}
          {detail}
        </View>
        {age}
        {chevron}
      </View>
    );
  if (ref === null && !unread) {
    return (
      <View {...a11y} accessible accessibilityLabel={label} style={{ backgroundColor: colors.surface }}>
        {body(false)}
      </View>
    );
  }
  return (
    <Pressable
      {...a11y}
      accessibilityRole={ref === null ? 'button' : 'link'}
      accessibilityLabel={label}
      accessibilityHint={ref === null ? 'Marks it as read' : ref.kind === 'signal' ? 'Opens the security signal' : 'Opens the conversation'}
      android_ripple={ripple(design)}
      onPress={() => onOpen(row, ref)}
      style={{ backgroundColor: colors.surface }}>
      {({ pressed }) => body(pressed && uiPlatform === 'ios')}
    </Pressable>
  );
}

const styles = StyleSheet.create({
  bulk: { flexDirection: 'row', alignItems: 'center' },
  grow: { flexGrow: 1 },
  list: { paddingBottom: 24 },
  loading: { padding: 32 },
  chipBar: { flexGrow: 0, flexShrink: 0 },
  chips: { alignItems: 'center', gap: 8, paddingTop: 4, paddingBottom: 12 },
  section: { marginBottom: 20 },
  row: { flexDirection: 'row', alignItems: 'center', gap: 12, paddingStart: 8, paddingEnd: 16, paddingVertical: 10 },
  leading: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  dot: { width: 8, height: 8, borderRadius: 4 },
  text: { flex: 1, gap: 2 },
  flex: { flex: 1 },
  stacked: { gap: 6, paddingStart: 8, paddingEnd: 16, paddingVertical: 12 },
  stackedTop: { flexDirection: 'row', alignItems: 'center', gap: 12 },
});
