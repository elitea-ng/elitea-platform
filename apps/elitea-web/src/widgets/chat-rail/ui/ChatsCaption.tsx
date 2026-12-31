/**
 * The sidebar's Chats caption (web and desktop): the name, which starts a new
 * chat, and its actions — search the chats, a new folder, a new chat and the
 * disclosure of the list. The web adds a "⋯" menu with the "Local work only"
 * switch (its Local work threads have no section of their own there) and, for a
 * person who may create a chat, "Import chat".
 *
 * A new chat is `/chat?create=1`, also on `/chat` itself
 * (`processes/chat/ui/useCreateChatReset.ts`). Without the right to create a
 * chat or a folder, its button is left out.
 *
 * Issue 3559: the caption sticks to the top of the rail's scroll region, over
 * the list, on an opaque copy of the rail's surface, so its actions stay in reach.
 */
import { useState } from 'react';

import { useNavigate } from '@tanstack/react-router';

import AddOutlinedIcon from '@mui/icons-material/AddOutlined';
import CheckIcon from '@mui/icons-material/Check';
import FileUploadOutlinedIcon from '@mui/icons-material/FileUploadOutlined';
import ChevronRightIcon from '@mui/icons-material/ChevronRight';
import CreateNewFolderOutlinedIcon from '@mui/icons-material/CreateNewFolderOutlined';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import MoreHorizIcon from '@mui/icons-material/MoreHoriz';
import SearchIcon from '@mui/icons-material/Search';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Menu from '@mui/material/Menu';
import Tooltip from '@mui/material/Tooltip';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { MenuRow, MenuRowIcon, MenuRowText, pressToOpen } from '@/shared/ui/native-menu';

import { useChatRailFilter, type ChatRailFilter } from '../model/chatRail';
import { SectionCaption } from './rows';

/** Starts a new chat. */
export function useStartChat(): () => void {
  const navigate = useNavigate();
  return () => void navigate({ to: '/chat', search: { create: '1' } as never });
}

function CaptionButton({ label, testId, onClick, expanded, children }: { readonly label: string; readonly testId: string; readonly onClick: () => void; readonly expanded?: boolean; readonly children: React.ReactNode }): React.JSX.Element {
  return (
    <Tooltip title={label}>
      <IconButton size="small" aria-label={label} aria-expanded={expanded} data-testid={testId} onClick={onClick}>
        {children}
      </IconButton>
    </Tooltip>
  );
}

function OptionsMenu({ filter, onImportChat }: { readonly filter: ChatRailFilter | null; readonly onImportChat: (() => void) | undefined }): React.JSX.Element {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const label = t('widgets.chatRail.more', 'More chat options');
  return (
    <>
      <IconButton size="small" aria-label={label} aria-haspopup="menu" data-testid="shell-chats-options" {...pressToOpen(setAnchor)}>
        <MoreHorizIcon fontSize="inherit" />
      </IconButton>
      <Menu anchorEl={anchor} open={anchor !== null} onClose={() => setAnchor(null)} slotProps={{ list: { dense: true } }}>
        {filter !== null && (
          <MenuRow
            role="menuitemcheckbox"
            aria-checked={filter.localWorkOnly}
            data-testid="shell-chats-local-work-only"
            onClick={() => {
              setAnchor(null);
              filter.setLocalWorkOnly(!filter.localWorkOnly);
            }}
          >
            <MenuRowIcon>{filter.localWorkOnly ? <CheckIcon /> : null}</MenuRowIcon>
            <MenuRowText>{t('widgets.chatRail.localWorkOnly', 'Local work only')}</MenuRowText>
          </MenuRow>
        )}
        {onImportChat !== undefined && (
          <MenuRow
            data-testid="shell-chats-import"
            onClick={() => {
              setAnchor(null);
              onImportChat();
            }}
          >
            <MenuRowIcon>
              <FileUploadOutlinedIcon />
            </MenuRowIcon>
            <MenuRowText>{t('widgets.chatRail.importChat', 'Import chat')}</MenuRowText>
          </MenuRow>
        )}
      </Menu>
    </>
  );
}

export interface ChatsCaptionProps {
  readonly open: boolean;
  readonly onToggle: () => void;
  /** Opens the list (a search opens it too). */
  readonly onExpand: () => void;
  /** Absent without the folder create right. */
  readonly onNewFolder?: (() => void) | undefined;
  /** Absent without the chat create right. */
  readonly onNewChat?: (() => void) | undefined;
  /** The web's "⋯" with the Local work filter. */
  readonly localWorkMenu?: boolean;
  /** Absent without the chat create right: the "⋯" menu's "Import chat". */
  readonly onImportChat?: (() => void) | undefined;
  /**
   * The rail surface the sticky caption paints under itself: the web rail's `sideBar`, the desktop sidebar's `secondary`.
   * Required, so a new host picks its own. Always opaque, also over the desktop's vibrancy tint: the rows that
   * scroll under the caption must not show through it, and an opaque strip only raises the text contrast.
   */
  readonly surface: 'sideBar' | 'secondary';
}

export function ChatsCaption({ open, onToggle, onExpand, onNewFolder, onNewChat, localWorkMenu = false, onImportChat, surface }: ChatsCaptionProps): React.JSX.Element {
  const filter = useChatRailFilter();
  const searchLabel = t('widgets.chatRail.search', 'Search chats');
  const disclosure = open ? t('desktop.chats.hide', 'Hide chats') : t('desktop.chats.show', 'Show chats');
  const toggleSearch = (): void => {
    if (filter === null) return;
    if (filter.searchOpen) filter.setQuery('');
    else onExpand();
    filter.setSearchOpen(!filter.searchOpen);
  };
  const actions = (
    <>
      {filter !== null && (
        <CaptionButton label={searchLabel} testId="shell-chats-search" onClick={toggleSearch} expanded={filter.searchOpen}>
          <SearchIcon fontSize="inherit" />
        </CaptionButton>
      )}
      {onNewFolder !== undefined && (
        <CaptionButton label={t('desktop.chats.newFolder', 'New folder')} testId="shell-chats-new-folder" onClick={onNewFolder}>
          <CreateNewFolderOutlinedIcon fontSize="inherit" />
        </CaptionButton>
      )}
      {onNewChat !== undefined && (
        <CaptionButton label={t('desktop.chats.new', 'New chat')} testId="shell-chats-new" onClick={onNewChat}>
          <AddOutlinedIcon fontSize="inherit" />
        </CaptionButton>
      )}
      {((localWorkMenu && filter !== null) || onImportChat !== undefined) && <OptionsMenu filter={localWorkMenu ? filter : null} onImportChat={onImportChat} />}
      <CaptionButton label={disclosure} testId="shell-chats-toggle" onClick={onToggle} expanded={open}>
        {open ? <ExpandMoreIcon fontSize="inherit" /> : <ChevronRightIcon fontSize="inherit" />}
      </CaptionButton>
    </>
  );
  return (
    <Box
      data-testid="shell-chats-caption-bar"
      sx={(theme: Theme) => ({ position: 'sticky', top: 0, zIndex: 1, background: surface === 'secondary' ? theme.vars.palette.background.secondary : theme.vars.palette.background.sideBar })}
    >
      <SectionCaption testId="shell-chats-caption" action={actions} {...(onNewChat !== undefined ? { onOpen: onNewChat } : {})}>
        {t('widgets.sidebar.nav.chat', 'Chats')}
      </SectionCaption>
    </Box>
  );
}
