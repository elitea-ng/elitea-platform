/**
 * The Chats list's row actions (`ConversationRowActions`) over the rail: the
 * route opens a conversation (a fork or a duplicate opens at once, playback
 * opens it with `playback=1`), a deleted open conversation leaves for the
 * blank chat, and the visibility switch is offered outside the public project
 * and the person's own.
 */
import { useNavigate } from '@tanstack/react-router';

import { useTeamAbilities } from '@/features/agent-teams';
import { useForkConversation } from '@/features/chat-conversation-list';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { unwrapBody } from '@/shared/api/unwrap';
import { useIsPublicProject } from '@/shared/lib/hooks/usePublicProjectId';
import { personalProjectIdOf } from '@/shared/lib/personalProject';
import { chatRoute, type AddressedChat } from '@/shared/lib/chatAddress';

import { conversationShareLink, copyText } from '../lib/conversationLink';
import type { ConversationRowActions } from '../lib/conversationMenu';
import { isOpenConversation, type ChatRail } from './chatRail';

export interface RowRights {
  readonly canArchive: boolean;
  readonly canMoveToFolder: boolean;
}

/** Neither the public project nor the person's own: a chat in it may be public. */
function useCanChangeVisibility(projectId: string | undefined): boolean {
  const author = useGetCurrentAuthor();
  const personal = personalProjectIdOf(unwrapBody(author.data));
  const isPublic = useIsPublicProject(projectId);
  if (projectId === undefined || isPublic) return false;
  return personal === undefined || personal !== projectId;
}

export function useRowActions(rail: ChatRail, openId: string, projectId: string | undefined, rights: RowRights, onError: (message: string) => void): ConversationRowActions {
  const navigate = useNavigate();
  const fork = useForkConversation({ projectId, toastError: onError });
  const canChangeVisibility = useCanChangeVisibility(projectId);
  const { canCreate: canSaveAsTeam } = useTeamAbilities(projectId);
  const openChat = (chat: AddressedChat): void => void navigate(chatRoute(projectId, chat));
  return {
    open: (conversation) => openChat(conversation),
    pin: rail.pin,
    rename: rail.rename,
    canModify: rail.canModify,
    canArchive: rights.canArchive,
    canMoveToFolder: rights.canMoveToFolder,
    canChangeVisibility,
    canSaveAsTeam,
    // The open conversation stays open when it is archived (an archive changes the lists, not the chat).
    archive: rail.archive,
    fork: (conversation) =>
      void fork(conversation.id).then((made) => {
        if (made !== undefined) openChat(made);
      }),
    duplicate: (conversation) =>
      void rail.duplicate(conversation).then((id) => {
        if (id !== undefined) openChat(id);
      }),
    exportAs: rail.exportAs,
    playback: (conversation) => void navigate({ ...chatRoute(projectId, conversation), search: { playback: '1' } as never }),
    setPrivate: rail.setPrivate,
    remove: (conversation) =>
      void rail.remove(conversation).then((removed) => {
        if (removed && isOpenConversation(conversation, openId)) void navigate({ to: '/chat' });
      }),
    folders: rail.folders.map((folder) => ({ id: folder.id, name: folder.name })),
    folderOf: (conversation) => rail.folders.find((folder) => folder.conversations.some((item) => item.id === conversation.id))?.id ?? null,
    moveToFolder: (conversation, folderId) => void rail.moveToFolder(conversation, folderId),
    linkOf: (conversation) => conversationShareLink(conversation, projectId),
    copy: copyText,
  };
}
