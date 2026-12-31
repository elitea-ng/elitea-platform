/**
 * The web rail's Chats: the caption — search, a new folder, a new chat, the
 * "⋯" with the Local work filter, the disclosure — and the list under it
 * (Pinned, folders, date groups, the Archived row). Both are the desktop
 * sidebar's own (`widgets/chat-rail`); the list's data comes from the
 * `ChatRailProvider` the rail is wrapped in (`Sidebar.tsx`).
 */
import { useState, type ReactNode } from 'react';

import { useNavigate } from '@tanstack/react-router';

import Box from '@mui/material/Box';

import { ImportChatDialog } from '@/features/chat-conversation-list';

import { chatRoute } from '@/shared/lib/chatAddress';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { ChatsCaption, ChatsSection, useChatsSectionOpen, useStartChat } from '@/widgets/chat-rail';

export interface SidebarChatsProps {
  readonly permissions: ReadonlySet<string>;
  readonly projectId: string | undefined;
  readonly pathname: string;
  /** Whether a new chat may be started here (`useCreateGate`). */
  readonly canCreateChat: boolean;
}

export function SidebarChats({ permissions, projectId, pathname, canCreateChat }: SidebarChatsProps): ReactNode {
  const [open, toggle, expand] = useChatsSectionOpen(pathname);
  const newChat = useStartChat();
  const [creatingFolder, setCreatingFolder] = useState(false);
  const [importing, setImporting] = useState(false);
  const navigate = useNavigate();
  const onNewFolder = permissions.has(PERMISSIONS.chat.folders.create)
    ? () => {
        expand();
        setCreatingFolder(true);
      }
    : undefined;
  // One block for the caption and its list: the sticky caption (issue 3559) lets go once the list has scrolled past.
  return (
    <Box>
      <ChatsCaption open={open} onToggle={toggle} onExpand={expand} onNewFolder={onNewFolder} onNewChat={canCreateChat ? newChat : undefined} localWorkMenu onImportChat={canCreateChat ? () => setImporting(true) : undefined} surface="sideBar" />
      {importing && <ImportChatDialog open onClose={() => setImporting(false)} projectId={projectId} onImported={(chat) => void navigate(chatRoute(projectId, chat))} />}
      {open && (
        <ChatsSection
          projectId={projectId}
          pathname={pathname}
          creatingFolder={creatingFolder}
          onCreatingFolderDone={() => setCreatingFolder(false)}
          canArchive={permissions.has(PERMISSIONS.chat.archive)}
          canMoveToFolder={permissions.has(PERMISSIONS.chat.folders.update)}
          canDeleteFolder={permissions.has(PERMISSIONS.chat.folders.delete)}
        />
      )}
    </Box>
  );
}
