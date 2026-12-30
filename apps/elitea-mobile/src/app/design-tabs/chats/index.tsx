import type { ObjectId } from '@/api/ids';
import { router, Stack, useLocalSearchParams } from 'expo-router';
import { useEffect, useMemo, useState } from 'react';

import { useDesign } from '@/design/DesignProvider';
import { buildChatRows } from '@/features/chats/chatListModel';
import { ConversationList, type ChatListItem, type ChatRowActions } from '@/features/chats/ConversationList';
import { UNTITLED } from '@/features/chats/ConversationRow';
import { UndoToast } from '@/features/chats/UndoToast';
import { usePendingDelete } from '@/features/chats/usePendingDelete';
import { sampleId } from '@/features/designGallery/sampleIds';
import { SAMPLE_CHATS, SAMPLE_ORIGIN, SAMPLE_PROJECT_NAME, SAMPLE_USER_NAME, sampleChatRow } from '@/features/designGallery/fixtures';
import { sampleAvatarOptions } from '@/features/home/HeaderAvatar';
import { WithMessageBar } from '@/features/messageBar/DockedMessageBar';
import { notificationBellAction } from '@/features/notifications/NotificationBell';
import { ProjectChip } from '@/features/projects/ProjectChip';
import { WorkspacePillView } from '@/features/workspaces/WorkspacePill';
import { bottomBarsClearance, headerActionOptions } from '@/ui';
import { StyleSheet, View } from 'react-native';

/**
 * Development builds only: the Chats tab chrome with sample conversations, drawn with the same
 * list, rows, sections, swipe actions, long-press menu and Undo toast as the real tab (D2), so a
 * screenshot of it is the list the user gets. Search is the Search tab's now
 * (`/design-tabs/search`). `?undo=1` shows a delete waiting out its Undo.
 */
export default function DesignChatsPreview() {
  const design = useDesign();
  const params = useLocalSearchParams<{ undo?: string }>();
  const [now] = useState(() => Date.now());
  const [pins, setPins] = useState<ReadonlyMap<ObjectId, boolean>>(new Map());
  const removal = usePendingDelete<ChatListItem, null>(null, () => {});
  const loaded = useMemo(() => SAMPLE_CHATS.map((c) => sampleChatRow(c, now)).map((r) => ({ ...r, created_at: r.updated_at, duration: -1, message_groups_count: 1 })), [now]);
  const overlay = useMemo(() => new Map([...pins].map(([id, pinned]) => [id, { pinned }])), [pins]);
  const hidden = useMemo(() => new Set(removal.waiting.map((item) => item.row.id)), [removal.waiting]);

  useEffect(() => {
    if (params.undo === '1') {
      const sample = loaded.find((row) => row.id === sampleId(3));
      if (sample) removal.start({ ...sample, age: '' });
    }
    // Once, when the preview opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const rows = buildChatRows({ loaded, savedPinned: [], overlay, hidden, now });
  const actions: ChatRowActions = {
    onDelete: async (row) => {
      removal.start(row);
      return true;
    },
    onTogglePin: (row) => setPins((prev) => new Map(prev).set(row.id, row.pinned !== true)),
    onRename: (row) => router.push({ pathname: '/design-rename', params: { name: row.name ?? '' } }),
  };
  return (
    <WithMessageBar>
      <Stack.Screen
        options={{
          ...sampleAvatarOptions(SAMPLE_USER_NAME, () => router.push('/design-settings')),
          ...headerActionOptions([{ ...notificationBellAction(3), onPress: () => router.push('/design-sheet') }], design),
        }}
      />
      <ConversationList
        rows={rows}
        now={now}
        onOpen={() => {}}
        actions={actions}
        bottomInset={bottomBarsClearance()}
        header={
          <>
            <View style={styles.project}>
              <ProjectChip label={SAMPLE_PROJECT_NAME} />
            </View>
            <WorkspacePillView origin={SAMPLE_ORIGIN} image={null} brand={null} />
          </>
        }
        empty={<View />}
      />
      <UndoToast
        text={removal.pending ? 'Chat deleted' : null}
        subject={removal.pending}
        subjectName={removal.pending ? removal.pending.name || UNTITLED : null}
        onUndo={removal.undo}
      />
    </WithMessageBar>
  );
}

const styles = StyleSheet.create({
  project: { paddingHorizontal: 8, alignItems: 'flex-start' },
});
