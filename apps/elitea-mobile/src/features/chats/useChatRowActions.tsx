import { router, useIsFocused } from 'expo-router';
import { useEffect, useMemo, useState, type ReactElement } from 'react';
import { AccessibilityInfo, Alert } from 'react-native';

import { speaksContract } from '@/api/discovery';
import type { ObjectId } from '@/api/ids';
import { forkStillInScope, runFork } from '@/api/queries/forkConversation';
import { queryClient } from '@/api/queryClient';
import { ACTION_REFUSED_BODY, ACTION_RETRY_BODY, actionFailedTitle } from '@/features/chats/actionCopy';
import type { ChatListItem, ChatRowActions } from '@/features/chats/chatRowActions';
import { UNTITLED } from '@/features/chats/ConversationRow';
import { clearSelectedChat } from '@/features/chats/selectedChat';
import { UndoToast } from '@/features/chats/UndoToast';
import { useArchiveAvailable, useListActionsAvailable } from '@/features/chats/useChatListData';
import { UNDO_WINDOW_MS, UNDO_WINDOW_SCREEN_READER_MS, usePendingDelete } from '@/features/chats/usePendingDelete';
import { log } from '@/lib/log';
import { getSession, useSession } from '@/state/session';
import { useWorkspaceInfo } from '@/state/workspaceInfo';
import { runConversationAction, subscribeActionFailures } from '@/sync/appConversationOps';
import { haptic } from '@/ui';

export interface DeleteScope {
  workspaceId: string | null;
  projectId: ObjectId | null;
}
export const sameDeleteScope = (a: DeleteScope, b: DeleteScope) => a.workspaceId === b.workspaceId && a.projectId === b.projectId;

export interface ChatRowActionsState {
  actions: ChatRowActions;
  /** Rows on their way out (a delete waiting out its undo): the list leaves them out. */
  hidden: ReadonlySet<ObjectId>;
  /** The row being forked, or null. */
  forkingId: ObjectId | null;
  /** "Chat archived" / "Chat deleted" with Undo: drawn over the list. */
  toast: ReactElement;
}

/**
 * What a chat row can do, for the Chats tab and Home's recent chats: pin, rename, fork, archive
 * (with an Undo, for the archive is the whole project's) and delete (asks first, then an Undo).
 * Pin, rename and archive are queued on the device, so they work offline.
 */
export function useChatRowActions(projectId: ObjectId | null, { localWorkOnly = false, onOpen }: { localWorkOnly?: boolean; onOpen: (id: ObjectId) => void }): ChatRowActionsState {
  const workspace = useWorkspaceInfo();
  const actionsAvailable = useListActionsAvailable();
  const archiveAvailable = useArchiveAvailable(projectId);
  // Fork (client contract 1.11): the whole history into a new chat, opened at once.
  const forkAvailable = speaksContract(workspace?.discovery, 1, 11);
  // The row being forked (busy until the new chat opens); one fork at a time.
  const [forkingId, setForkingId] = useState<ObjectId | null>(null);
  const workspaceId = useSession((session) => session.workspaceId);
  const deleteScope = useMemo(() => ({ workspaceId, projectId }), [workspaceId, projectId]);
  // The delete goes to the project (and workspace) the row was in when it was confirmed:
  // conversation ids are per project, so the same id elsewhere is another chat.
  const removal = usePendingDelete<ChatListItem, DeleteScope>(deleteScope, (row, scope) => {
    if (scope.projectId === null) return;
    if (getSession().workspaceId !== scope.workspaceId) {
      // Switched workspace (or signed out) inside the window: the session and store are
      // another workspace's now, so the id means nothing there. Never send it.
      log.warn('pending delete dropped: workspace changed', { conversationId: row.id });
      return;
    }
    // Returned, so the row stays hidden until the list shows the delete (queued) or it is sent.
    return runConversationAction(scope.projectId, row.id, { kind: 'delete' }).then((result) => {
      if (result === 'failed') Alert.alert(actionFailedTitle({ kind: 'delete' }), ACTION_RETRY_BODY);
    });
  }, sameDeleteScope);
  const hidden = useMemo(
    () => new Set(removal.waiting.filter((item) => item.scope.projectId === projectId).map((item) => item.row.id)),
    [removal.waiting, projectId],
  );

  // The archive is sent at once; its Undo (an unarchive) is offered for as long as a delete's.
  const [archived, setArchived] = useState<{ row: ChatListItem; scope: DeleteScope } | null>(null);
  useEffect(() => {
    if (archived === null) return;
    const started = Date.now();
    const end = () => setArchived((now) => (now === archived ? null : now));
    let timer = setTimeout(end, UNDO_WINDOW_MS);
    void AccessibilityInfo.isScreenReaderEnabled?.()
      .then((on) => {
        if (!on || Date.now() - started >= UNDO_WINDOW_MS) return;
        clearTimeout(timer);
        timer = setTimeout(end, UNDO_WINDOW_SCREEN_READER_MS);
      })
      .catch(() => {});
    return () => clearTimeout(timer);
  }, [archived]);

  // Another tab or screen in front: the Undo is out of sight, so a waiting delete is sent, and
  // the other list of chats leaves the row out too.
  const focused = useIsFocused();
  const { commitNow } = removal;
  useEffect(() => {
    if (!focused) commitNow();
  }, [focused, commitNow]);

  // A queued action the workspace refused: the list goes back to what it says; say why. A screen
  // pushed over this one (Archived chats) is asked first and may take it (src/sync/actionFailures.ts).
  useEffect(
    () =>
      subscribeActionFailures((op) => {
        if (op.projectId !== projectId) return false;
        Alert.alert(actionFailedTitle(op.action), ACTION_REFUSED_BODY);
        return true;
      }),
    [projectId],
  );

  const confirmDelete = (row: ChatListItem): Promise<boolean> =>
    new Promise((resolve) => {
      if (projectId === null) {
        resolve(false);
        return;
      }
      // Delete always asks first (§4.11), then waits out a short Undo before it is sent.
      Alert.alert(
        `Delete “${row.name || UNTITLED}”?`,
        'The chat and its messages are deleted in this workspace, on every device.',
        [
          { text: 'Cancel', style: 'cancel', onPress: () => resolve(false) },
          {
            text: 'Delete',
            style: 'destructive',
            onPress: () => {
              haptic('swipeActionThreshold');
              // The open chat is going: the detail column closes with it.
              clearSelectedChat(deleteScope, row.id);
              setArchived(null);
              removal.start(row);
              resolve(true);
            },
          },
        ],
        { cancelable: true, onDismiss: () => resolve(false) },
      );
    });

  const actions: ChatRowActions = {
    onDelete: projectId === null ? null : confirmDelete,
    // Pin and rename are the Chats list's; the Local work list offers Delete only.
    onTogglePin:
      actionsAvailable && !localWorkOnly && projectId !== null
        ? (row) => {
            haptic('tabOrChipChange');
            const action = { kind: 'pin', pinned: row.pinned !== true } as const;
            void runConversationAction(projectId, row.id, action).then((result) => {
              if (result === 'failed') Alert.alert(actionFailedTitle(action), ACTION_RETRY_BODY);
            });
          }
        : null,
    onRename: actionsAvailable && !localWorkOnly ? (row) => router.push({ pathname: '/rename', params: { id: String(row.id), name: row.name ?? '' } }) : null,
    // Archive (client contract 1.10): queued like pin, so it works offline; the row leaves at once.
    onToggleArchive:
      archiveAvailable && !localWorkOnly && projectId !== null
        ? (row) => {
            haptic('tabOrChipChange');
            const action = { kind: 'archive', archived: true } as const;
            const item = { row, scope: deleteScope };
            // One Undo at a time: a delete still waiting is sent, as with a second delete.
            removal.commitNow();
            setArchived(item);
            void runConversationAction(projectId, row.id, action).then((result) => {
              if (result !== 'failed') return;
              setArchived((now) => (now === item ? null : now));
              Alert.alert(actionFailedTitle(action), ACTION_RETRY_BODY);
            });
          }
        : null,
    onFork:
      forkAvailable && !localWorkOnly && projectId !== null
        ? (row) => {
            if (forkingId !== null) return;
            setForkingId(row.id);
            // The new chat opens only in the workspace and project the fork started in: ids are
            // per project, so after a switch the same id is another chat.
            const scope = deleteScope;
            void runFork(queryClient, projectId, row.id)
              .then((result) => {
                if (!result.ok) Alert.alert("Couldn't fork the chat", result.message);
                else if (forkStillInScope(scope)) onOpen(result.row.id);
                else log.info('fork done after a scope switch; not opened', { conversationId: result.row.id });
              })
              .finally(() => setForkingId(null));
          }
        : null,
  };

  const undoArchive = archived !== null && removal.pending === null && sameDeleteScope(archived.scope, deleteScope) ? archived.row : null;
  const subject = removal.pending ?? undoArchive;
  const toast = (
    <UndoToast
      text={removal.pending ? 'Chat deleted' : undoArchive ? 'Chat archived' : null}
      subject={subject}
      subjectName={subject ? subject.name || UNTITLED : null}
      onUndo={() => {
        if (undoArchive === null || projectId === null) {
          removal.undo();
          return;
        }
        setArchived(null);
        const action = { kind: 'archive', archived: false } as const;
        void runConversationAction(projectId, undoArchive.id, action).then((result) => {
          if (result === 'failed') Alert.alert(actionFailedTitle(action), ACTION_RETRY_BODY);
        });
      }}
    />
  );
  return { actions, hidden, forkingId, toast };
}
