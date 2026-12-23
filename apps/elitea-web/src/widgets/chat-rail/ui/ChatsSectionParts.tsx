/**
 * The parts of the sidebar's Chats list (`ChatsSection.tsx`): a date group
 * with its disclosure caption, the conversation rows, a folder row (a drop
 * target, with its own menu: Rename, Pin / Unpin, Delete…), the recent
 * chats' drop area, the name field of a new or renamed folder and the drag
 * preview. Their own file for the 400-line budget.
 */
import { useEffect, useState, type KeyboardEvent, type ReactNode } from 'react';

import { DragOverlay, useDroppable } from '@dnd-kit/core';

import FolderOutlinedIcon from '@mui/icons-material/FolderOutlined';
import Box from '@mui/material/Box';
import InputBase from '@mui/material/InputBase';
import type { Theme } from '@mui/material/styles';

import type { Conversation } from '@/entities/conversation';
import { t } from '@/shared/i18n';
import { isLocalWorkConversation } from '@/shared/lib/localWork';
import { NAME_MAX_LENGTH, exceedsLimit, isNearLimit } from '@/shared/lib/textLimits';
import { CharacterCounter } from '@/shared/ui/CharacterCounter';
import { NeedsYouButton } from '@/shared/ui/ConversationActivity';

import type { ConversationRowActions } from '../lib/conversationMenu';
import { isOpenConversation, type ChatRail } from '../model/chatRail';
import { useNeedsYouGroup, type NeedsYouGroup } from '../model/useNeedsYouGroup';
import { folderDropId, UNGROUPED_DROP_ID, type useSidebarChatDrag } from '../model/useSidebarChatDrag';
import { ConversationRow, type NativeContextMenu } from './ConversationRow';
import { FolderClosedIcon, FolderOpenIcon, PinnedStatus } from './folderIcons';
import { FolderMenu } from './FolderMenu';
import { CHILD_INDENT, ShellRow } from './rows';

/** What every conversation row of the list shares: its actions, the project, the desktop's native menu. */
export interface RowEnv {
  readonly actions: ConversationRowActions;
  readonly projectId: string | undefined;
  readonly onNativeContextMenu?: NativeContextMenu | undefined;
  /** The list shows the Local work threads (the web's "Local work only" filter). */
  readonly localWork?: boolean;
}

/** How long a dragged row hovers a closed folder before it opens. */
const OPEN_ON_HOVER_MS = 600;

export const LIST_SX = { margin: 0, padding: 0, listStyle: 'none' } as const;

interface GroupProps {
  readonly caption: string;
  readonly count: number;
  readonly open: boolean;
  readonly onToggle: () => void;
  readonly children: ReactNode;
  /** The header's "N needs you" control (`ChatGroup`). */
  readonly needsYou?: ReactNode;
}

/**
 * A date group, drawn as Local work draws a folder: an open or closed folder
 * in the icon column (a group the listing made, like "Today", is a folder too), the caption on the text edge its chats share, the count at the right
 * while it is closed.
 */
function Group({ caption, count, open, onToggle, children, needsYou }: GroupProps): React.JSX.Element {
  return (
    <li>
      <Box component="h3" sx={{ margin: 0, font: 'inherit' }}>
        <ShellRow
          testId="shell-chats-group"
          muted
          icon={open ? <FolderOpenIcon /> : <FolderClosedIcon />}
          ariaExpanded={open}
          label={caption}
          labelClassName="shell-group-caption"
          metaTestId="shell-chats-group-count"
          {...(open ? {} : { meta: String(count) })}
          statusAction={needsYou}
          onClick={onToggle}
        />
      </Box>
      {open && (
        <Box component="ul" sx={LIST_SX}>
          {children}
        </Box>
      )}
    </li>
  );
}

interface ChatGroupProps {
  readonly caption: string;
  readonly count: number;
  readonly open: boolean;
  readonly onToggle: () => void;
  /** The group's rows the list holds, and the listing's `needs_you` for the whole group (client contract 1.12). */
  readonly rows: readonly Conversation[];
  readonly serverNeedsYou?: number | undefined;
  readonly openId: string;
  readonly env: RowEnv;
  /** "Show more", when the listing has more of the group. */
  readonly onMore?: (() => void) | undefined;
}

/**
 * A date group (or Pinned) with its rows. Its "N needs you" is a control
 * (issue 3915). When the one chat that needs the person is among the rows,
 * it opens it. Otherwise it shows only the shown rows that need the person,
 * until pressed again or "Show all chats"; with none of them paged in yet it
 * opens the group and loads the next page. It filters the rows the list
 * already holds: the listing has no such filter, so "Show more" stays.
 */
export function ChatGroup({ caption, count, open, onToggle, rows, serverNeedsYou, openId, env, onMore }: ChatGroupProps): React.JSX.Element {
  const group = useNeedsYouGroup({ rows, serverNeedsYou, shown: shownRows(rows, env), open, onOpen: onToggle, onOpenChat: env.actions.open, onMore });
  const { filtered, matches } = group;
  return (
    <Group caption={caption} count={count} open={open} onToggle={onToggle} needsYou={<NeedsYouButton count={group.needsYou} pressed={filtered} onClick={group.press} />}>
      <Rows conversations={filtered ? matches : rows} openId={openId} indent={CHILD_INDENT} env={env} />
      {onMore !== undefined && <ShowMore indent={CHILD_INDENT} onClick={onMore} />}
      {filtered && (
        <li>
          <ShellRow testId="shell-chats-show-all" muted indent={CHILD_INDENT} label={t('desktop.chats.showAllInGroup', 'Show all chats')} onClick={group.showAll} />
        </li>
      )}
    </Group>
  );
}

interface RowsProps {
  readonly conversations: readonly Conversation[];
  readonly openId: string;
  readonly indent: number;
  readonly env: RowEnv;
}

/** The rows a group shows. The listing already leaves Local work threads out; a row that still says so belongs to the Local work section above. */
function shownRows(conversations: readonly Conversation[], env: RowEnv): readonly Conversation[] {
  return env.localWork === true ? conversations : conversations.filter((conversation) => !isLocalWorkConversation(conversation));
}

function Rows({ conversations, openId, indent, env }: RowsProps): React.JSX.Element {
  const shown = shownRows(conversations, env);
  return (
    <>
      {shown.map((conversation) => (
        <li key={conversation.id}>
          <ConversationRow conversation={conversation} selected={isOpenConversation(conversation, openId)} indent={indent} actions={env.actions} projectId={env.projectId} onNativeContextMenu={env.onNativeContextMenu} />
        </li>
      ))}
    </>
  );
}

function ShowMore({ indent, onClick }: { readonly indent: number; readonly onClick: () => void }): React.JSX.Element {
  return (
    <li>
      <ShellRow testId="shell-chats-more" muted indent={indent} label={t('desktop.chats.showMore', 'Show more')} onClick={onClick} />
    </li>
  );
}

export type Drag = ReturnType<typeof useSidebarChatDrag>;

interface FolderProps {
  readonly rail: ChatRail;
  readonly folder: ChatRail['folders'][number];
  readonly expanded: boolean;
  readonly onToggle: () => void;
  readonly onExpand: () => void;
  readonly openId: string;
  readonly env: RowEnv;
  readonly drag: Drag;
  /** Holds `PERMISSIONS.chat.folders.update` / `.delete` in this project. */
  readonly canUpdateFolder: boolean;
  readonly canDeleteFolder: boolean;
}

/** A folder's "N needs you" (issue 3965): the same behaviour as a date group, over the folder's loaded rows. */
function useFolderNeedsYou(rail: ChatRail, folder: ChatRail['folders'][number], expanded: boolean, onExpand: () => void, env: RowEnv): NeedsYouGroup {
  return useNeedsYouGroup({
    rows: folder.conversations,
    serverNeedsYou: folder.needsYou,
    shown: shownRows(folder.conversations, env),
    open: expanded,
    onOpen: onExpand,
    onOpenChat: env.actions.open,
    onMore: rail.hasMore(folder) ? () => rail.loadMoreInFolder(folder.id) : undefined,
  });
}

/** A folder row (a drop target), and its conversations while it is open. A dragged row that hovers a closed folder opens it. */
export function FolderItem({ rail, folder, expanded, onToggle, onExpand, openId, env, drag, canUpdateFolder, canDeleteFolder }: FolderProps): React.JSX.Element {
  const id = folderDropId(folder.id);
  const [renaming, setRenaming] = useState(false);
  const { isOver, setNodeRef } = useDroppable({ id, disabled: !env.actions.canMoveToFolder });
  const dropActive = isOver && drag.getDropAreaState(id).isValidDropTarget;
  useEffect(() => {
    if (!dropActive || expanded) return undefined;
    const timer = window.setTimeout(onExpand, OPEN_ON_HOVER_MS);
    return () => window.clearTimeout(timer);
  }, [dropActive, expanded, onExpand]);
  const count = folder.total ?? folder.conversations.length;
  // "N needs you" is a control beside the folder's button, so the hover menu cannot cover it (issue 3965).
  const group = useFolderNeedsYou(rail, folder, expanded, onExpand, env);
  const owner = rail.canModifyFolder(folder);
  return (
    <li>
      <Box ref={setNodeRef}>
        {renaming ? (
          <FolderNameField
            initial={folder.name}
            label={t('desktop.chats.renameFolderLabel', 'Folder name')}
            testId="shell-chats-folder-name"
            onDone={(name) => {
              setRenaming(false);
              if (name !== null && name !== '') rail.renameFolder(folder.id, name);
            }}
          />
        ) : (
          <ShellRow
            testId="shell-chats-folder"
            icon={expanded ? <FolderOpenIcon /> : <FolderClosedIcon />}
            ariaExpanded={expanded}
            label={folder.name}
            meta={String(count)}
            status={<PinnedStatus pinned={folder.isPinned === true} />}
            statusAction={group.needsYou > 0 ? <NeedsYouButton count={group.needsYou} pressed={group.filtered} onClick={group.press} /> : undefined}
            dropActive={dropActive}
            onClick={onToggle}
            trailingOnHover
            trailing={
              <FolderMenu
                name={folder.name}
                pinned={folder.isPinned === true}
                canUpdate={owner && canUpdateFolder}
                canDelete={owner && canDeleteFolder}
                onRename={() => setRenaming(true)}
                onPin={(pin) => rail.pinFolder(folder.id, pin)}
                onDelete={() => rail.deleteFolder(folder.id)}
              />
            }
          />
        )}
      </Box>
      {expanded && (
        <Box component="ul" sx={LIST_SX}>
          <Rows conversations={group.filtered ? group.matches : folder.conversations} openId={openId} indent={CHILD_INDENT} env={env} />
          {rail.hasMore(folder) && <ShowMore indent={CHILD_INDENT} onClick={() => rail.loadMoreInFolder(folder.id)} />}
          {group.filtered && (
            <li>
              <ShellRow testId="shell-chats-show-all" muted indent={CHILD_INDENT} label={t('desktop.chats.showAllInGroup', 'Show all chats')} onClick={group.showAll} />
            </li>
          )}
        </Box>
      )}
    </li>
  );
}

/** The recent chats: a drop target that takes a row out of its folder. */
export function RecentArea({ drag, children }: { readonly drag: Drag; readonly children: ReactNode }): React.JSX.Element {
  const { isOver, setNodeRef } = useDroppable({ id: UNGROUPED_DROP_ID });
  const valid = drag.getDropAreaState(UNGROUPED_DROP_ID).isValidDropTarget;
  return (
    <li>
      <Box
        ref={setNodeRef}
        data-testid="shell-chats-recent"
        sx={(theme: Theme) => ({
          borderRadius: theme.vars.shape.radiusSm,
          outline: isOver && valid ? `1px solid ${theme.vars.palette.primary.main}` : undefined,
          outlineOffset: -1,
        })}
      >
        <Box component="ul" sx={LIST_SX}>
          {children}
          {valid && (
            <li>
              <ShellRow testId="shell-chats-drop-out" muted indent={CHILD_INDENT} label={t('desktop.chats.dropOutOfFolder', 'Drop here to take it out of the folder')} onClick={() => undefined} />
            </li>
          )}
        </Box>
      </Box>
    </li>
  );
}

interface FolderNameFieldProps {
  readonly onDone: (name: string | null) => void;
  readonly initial?: string;
  readonly label?: string;
  readonly testId?: string;
}

/** A folder's name, new or renamed: Enter saves it, Escape or leaving the field cancels. */
export function FolderNameField({ onDone, initial = '', label = t('desktop.chats.newFolderLabel', 'New folder name'), testId = 'shell-chats-new-folder-name' }: FolderNameFieldProps): React.JSX.Element {
  const [value, setValue] = useState(initial);
  const tooLong = exceedsLimit(value, NAME_MAX_LENGTH);
  // Enter does not save a name past the limit (issue 1968); the counter says by how much.
  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>): void => {
    if (event.key === 'Enter') {
      if (!tooLong) onDone(value.trim());
    } else if (event.key === 'Escape') onDone(null);
  };
  return (
    <Box component="li" sx={(theme: Theme) => ({ paddingLeft: 1, paddingRight: 0.5, minHeight: '1.75rem', display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 1, color: theme.vars.palette.text.metrics })}>
      <FolderOutlinedIcon aria-hidden sx={{ width: '1rem', height: '1rem' }} />
      <InputBase
        value={value}
        placeholder={t('desktop.chats.newFolderPlaceholder', 'Folder name')}
        onChange={(event) => setValue(event.target.value)}
        onKeyDown={onKeyDown}
        onBlur={() => onDone(null)}
        inputRef={(node: HTMLInputElement | null) => node?.focus()}
        inputProps={{ 'aria-label': label, 'aria-invalid': tooLong || undefined, 'data-testid': testId }}
        sx={(theme: Theme) => ({
          flex: 1,
          paddingX: 0.5,
          borderRadius: theme.vars.shape.radiusSm,
          border: `1px solid ${theme.vars.palette.primary.main}`,
          background: theme.vars.palette.background.default,
          typography: 'labelSmall',
        })}
      />
      <CharacterCounter
        value={value}
        maxLength={NAME_MAX_LENGTH}
        visible={isNearLimit(value, NAME_MAX_LENGTH)}
        textVariant="labelSmall"
        sx={{ flexBasis: '100%' }}
        data-testid={`${testId}-counter`}
      />
    </Box>
  );
}

/** The dragged row, following the pointer. */
export function DragPreview({ drag }: { readonly drag: Drag }): React.JSX.Element {
  const dragged = drag.draggedItems[0];
  return (
    <DragOverlay dropAnimation={null}>
      {dragged === undefined ? null : (
        <Box
          data-testid="shell-chats-drag-preview"
          sx={(theme: Theme) => ({
            paddingX: 1,
            minHeight: '1.75rem',
            display: 'flex',
            alignItems: 'center',
            maxWidth: '14rem',
            borderRadius: theme.vars.shape.radiusSm,
            background: theme.vars.palette.background.secondary,
            boxShadow: theme.vars.shadows[4],
            typography: 'labelSmall',
            color: theme.vars.palette.text.secondary,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          })}
        >
          {dragged.name === '' ? t('desktop.chats.untitled', 'Untitled chat') : dragged.name}
        </Box>
      )}
    </DragOverlay>
  );
}

