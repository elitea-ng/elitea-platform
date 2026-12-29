import { router, Stack, useIsFocused } from 'expo-router';
import { useEffect, useMemo, useRef, useState } from 'react';
import { ActivityIndicator, StyleSheet, View } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';

import { speaksContract } from '@/api/discovery';
import { flattenConversationPages, useConversations, useLocalWorkConversations } from '@/api/queries/conversations';
import { FORK_BUSY_TEXT } from '@/api/queries/forkConversation';
import { OfflineNotice } from '@/components/OfflineNotice';
import { StatusScreen } from '@/components/StatusScreen';
import { PullRefresh } from '@/components/PullRefresh';
import { useDesign } from '@/design/DesignProvider';
import { buildChatRows, buildSearchRows } from '@/features/chats/chatListModel';
import { ThreadView } from '@/features/chat/ThreadView';
import { ConversationList, type ChatListItem } from '@/features/chats/ConversationList';
import { isOfflineError, OFFLINE_EMPTY } from '@/features/chats/offlineEmpty';
import {
  useArchivedListAvailable,
  useConversationSearch,
  useListActionsAvailable,
  useSavedPinnedRows,
} from '@/features/chats/useChatListData';
import { useChatRowActions } from '@/features/chats/useChatRowActions';
import { selectChat, useSelectedChat } from '@/features/chats/selectedChat';
import { isTwoPane, listPaneWidth, useScreenWidth } from '@/features/chats/twoPane';
import { HANDOFF_CONTRACT } from '@/features/localWork/model';
import { useProjectSelection } from '@/features/projects/useProjectSelection';
import { WorkspacePill } from '@/features/workspaces/WorkspacePill';
import { useCoarseClock } from '@/lib/useCoarseClock';
import { useSession } from '@/state/session';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import { useConversationOverlay } from '@/sync/appConversationOps';
import { Button, EmptyState, ListRow, ListSection, searchBarOptions, SegmentedControl } from '@/ui';
import { identity } from '@/config/identity';

/**
 * The signed-in user's conversations in the selected project: Pinned on top, then by day;
 * rename, pin, archive (client contract 1.10, with a link to Archived chats) and delete (swipe, long press, accessibility actions; queued on the device and
 * sent when the workspace can take them); and full-text search over the titles and messages
 * kept on the device, which works offline (src/db/search.ts).
 *
 * At regular width (iPad full screen, 2/3 Split View, a wide Stage Manager window; issue #15)
 * the list and the selected chat sit side by side: a tap opens the chat in the detail column.
 * Below it, the phone stack: a tap pushes the chat's own screen. The selection is kept across
 * a change of width: collapsing with a chat open pushes that chat, and a chat opened on its own
 * screen is the one selected when the two panes come back. The lock screen and the privacy
 * cover sit above both columns, like any screen.
 */
export default function ConversationsScreen() {
  const design = useDesign();
  const { colors } = design;
  const selection = useProjectSelection();
  const projectId = selection.projectId;
  const chats = useConversations(projectId);
  // The Local work filter (desktop agent threads, `source=local_work`): its own list, cache and
  // cursor; offered from the server version that has the cloud handoff (client contract 1.8).
  const workspace = useWorkspaceInfo();
  const localWorkOffered = speaksContract(workspace?.discovery, HANDOFF_CONTRACT.major, HANDOFF_CONTRACT.minor);
  const [filter, setFilter] = useState<'chats' | 'local_work'>('chats');
  const localWorkOnly = localWorkOffered && filter === 'local_work';
  const localWork = useLocalWorkConversations(projectId, localWorkOnly);
  const conversations = localWorkOnly ? localWork : chats;
  const all = flattenConversationPages(conversations.data?.pages);
  const offline = conversations.data?.pages.some((page) => page.offline === true) ?? false;
  const [query, setQuery] = useState('');
  const searching = query.trim() !== '';
  const actionsAvailable = useListActionsAvailable();
  const archivedListAvailable = useArchivedListAvailable();
  const overlay = useConversationOverlay(projectId);
  const savedPinned = useSavedPinnedRows(projectId, actionsAvailable);
  const hits = useConversationSearch(projectId, query, localWorkOnly ? 'local_work' : 'chat');
  const workspaceId = useSession((session) => session.workspaceId);
  const deleteScope = useMemo(() => ({ workspaceId, projectId }), [workspaceId, projectId]);
  const screen = useScreenWidth();
  const twoPane = isTwoPane(screen.width);
  const selectedId = useSelectedChat(deleteScope);
  const focused = useIsFocused();
  // Ages, date sections and the activity checks (a finished turn's lasts a day) move on with it.
  const now = useCoarseClock(focused);
  // Two panes collapsing into the phone stack with a chat open (rotation, Split View, Stage
  // Manager): that chat is pushed, so it stays open. Only a change seen after the first layout
  // counts: the window's width is a guess until the screen has measured its own.
  const wasTwoPane = useRef<boolean | null>(null);
  useEffect(() => {
    if (!screen.measured) return;
    const was = wasTwoPane.current;
    wasTwoPane.current = twoPane;
    if (was === true && !twoPane && focused && selectedId !== null) {
      router.push({ pathname: '/c/[id]', params: { id: String(selectedId) } });
    }
  }, [screen.measured, twoPane, focused, selectedId]);
  const { actions, hidden, forkingId, toast } = useChatRowActions(projectId, { localWorkOnly, onOpen: (id) => open({ id }) });
  const rows = useMemo(
    () =>
      searching
        ? buildSearchRows({ hits, loaded: all, query, overlay, hidden, now, localWork: localWorkOnly })
        : buildChatRows({ loaded: all, savedPinned: actionsAvailable && !localWorkOnly ? savedPinned : [], overlay, hidden, now, localWork: localWorkOnly }),
    [searching, hits, all, query, overlay, hidden, savedPinned, actionsAvailable, localWorkOnly, now],
  );

  // The native search field lives in the navigation bar (iOS UISearchController, Android
  // header search view). It searches the titles and messages kept on the device (the
  // encrypted store's full-text index), so it works offline too.
  // Two panes share one navigation bar: an inline title there, so the bar keeps one height and
  // the detail column (which starts under it) does not move while the list scrolls.
  const header = (
    <Stack.Screen options={{ ...searchBarOptions(design, { placeholder: 'Search chats', onChange: setQuery }), headerLargeTitle: !twoPane }} />
  );

  if (selection.noProject) {
    return <StatusScreen title="No active project" body="Your account has no active project in this workspace." />;
  }
  if (selection.projectId === null || conversations.isLoading) {
    return (
      <View style={[styles.center, { backgroundColor: colors.background }]}>
        <ActivityIndicator color={colors.accent} />
      </View>
    );
  }
  if (conversations.error && all.length === 0) {
    // No connection and nothing saved on the device yet (§4.9 "offline with no cache"): say so,
    // with the Elitea mark (no data was lost), instead of a generic failure.
    if (isOfflineError(conversations.error)) {
      return (
        <StatusScreen mark="small" title={OFFLINE_EMPTY.title} body={OFFLINE_EMPTY.body}>
          <Button title="Try again" size="small" variant="tonal" onPress={() => void conversations.refetch()} />
        {localWorkOnly ? <Button title="Show chats" size="small" variant="plain" onPress={() => setFilter('chats')} /> : null}
        </StatusScreen>
      );
    }
    return (
      <StatusScreen title="Couldn't load conversations" body="Check your connection and try again.">
        <Button title="Try again" size="small" variant="tonal" onPress={() => void conversations.refetch()} />
        {localWorkOnly ? <Button title="Show chats" size="small" variant="plain" onPress={() => setFilter('chats')} /> : null}
      </StatusScreen>
    );
  }

  function open(row: Pick<ChatListItem, 'id'>) {
    if (twoPane) selectChat(deleteScope, row.id);
    else router.push({ pathname: '/c/[id]', params: { id: String(row.id) } });
  }

  const list = (
    <>
      <ConversationList
        rows={rows}
        now={now}
        results={searching}
        onOpen={open}
        selectedId={twoPane ? selectedId : null}
        opensInPlace={twoPane}
        onLayout={twoPane ? undefined : screen.onLayout}
        busyId={forkingId}
        busyText={FORK_BUSY_TEXT}
        // Offline too: the actions are queued on the device and sent on reconnect.
        actions={actions}
        refreshControl={
          <PullRefresh refetch={conversations.refetch} />
        }
        header={
          <>
            <WorkspacePill />
            {localWorkOffered ? (
              <View style={styles.filter}>
                <SegmentedControl
                  accessibilityLabel="Show"
                  value={filter}
                  onChange={setFilter}
                  segments={[
                    { value: 'chats', label: 'Chats' },
                    { value: 'local_work', label: 'Local work' },
                  ]}
                />
              </View>
            ) : null}
            <OfflineNotice visible={offline} />
          </>
        }
        onEndReached={() => {
          if (conversations.hasNextPage && !conversations.isFetchingNextPage) {
            void conversations.fetchNextPage();
          }
        }}
        empty={
          searching ? (
            <EmptyState mark="small" title={`Nothing found for “${query.trim()}”`} body="Try another word from the chat's title or its messages." />
          ) : localWorkOnly ? (
            <EmptyState
              title="No Local work yet"
              body={`Threads you start in the ${identity.shortName} desktop app appear here. Send one to the cloud to continue it from your phone.`}
            />
          ) : (
            <EmptyState
              title="Ask me anything"
              body="Your conversations with workspace agents will appear here."
              action={{ title: 'New chat', onPress: () => router.push('/new') }}
            />
          )
        }
        footer={
          <>
            {conversations.isFetchingNextPage ? <ActivityIndicator style={styles.footer} color={colors.accent} /> : null}
            {/* At the end: it is looked for rarely, and the newest chats come first. */}
            {archivedListAvailable && !localWorkOnly && !searching && !conversations.hasNextPage ? (
              <ListSection style={styles.archivedLink}>
                <ListRow title="Archived chats" icon="archive" onPress={() => router.push('/archived')} testID="archived-chats-link" />
              </ListSection>
            ) : null}
          </>
        }
      />
      {toast}
    </>
  );

  if (!twoPane) {
    return (
      <>
        {header}
        {list}
      </>
    );
  }
  return (
    <>
      {header}
      <View testID="chats-two-pane" style={[styles.row, { backgroundColor: colors.background }]} onLayout={screen.onLayout}>
        <View
          testID="chats-list-pane"
          style={[styles.listPane, { width: listPaneWidth(screen.width), borderEndColor: colors.separator }]}>
          {list}
        </View>
        {/* The detail column starts under the (translucent) navigation bar: its safe area. */}
        <SafeAreaView edges={['top']} style={styles.flex} testID="chats-detail-pane">
          {selectedId !== null ? (
            <ThreadView key={`${workspaceId ?? ''}:${projectId}:${selectedId}`} id={String(selectedId)} chrome="pane" inFront={focused} />
          ) : (
            <EmptyState
              mark="none"
              title="No chat selected"
              body="Choose a chat from the list, or start a new one."
              action={{ title: 'New chat', onPress: () => router.push('/new') }}
            />
          )}
        </SafeAreaView>
      </View>
    </>
  );
}

const styles = StyleSheet.create({
  center: { flex: 1, alignItems: 'center', justifyContent: 'center' },
  footer: { padding: 16 },
  filter: { paddingHorizontal: 16, paddingBottom: 8 },
  archivedLink: { marginHorizontal: 16, marginBottom: 12 },
  flex: { flex: 1 },
  row: { flex: 1, flexDirection: 'row' },
  listPane: { borderEndWidth: StyleSheet.hairlineWidth },
});
