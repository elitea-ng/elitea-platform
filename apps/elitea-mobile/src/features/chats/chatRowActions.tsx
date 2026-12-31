import type { ObjectId } from '@/api/ids';
import type { RowAction } from '@/components/SwipeActions';
import type { SnippetPart } from '@/db/search';
import { ActionMenu, type ActionMenuItem } from '@/features/chat/ActionMenu';
import type { ActivityGlyphKind } from '@/features/chats/activity';
import { UNTITLED } from '@/features/chats/ConversationRow';
import type { WorkspaceExecutor } from '@/features/localWork/model';

/** A chat's row and what it can do: the same on the Chats tab, Archived chats and Home. */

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

export function rowActions(row: ChatListItem, actions: ChatRowActions | null): RowActionSet {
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

export function hasRowActions(actions: ChatRowActions | null): boolean {
  return actions !== null && Object.values(actions).some(Boolean);
}

/** The row's long-press menu; closed while `row` is null. */
export function ChatRowMenu({ row, actions, onClose }: { row: ChatListItem | null; actions: ChatRowActions | null; onClose: () => void }) {
  const items: ActionMenuItem[] = [];
  if (row !== null) {
    const { pin, rename, archive, fork, remove } = rowActions(row, actions);
    for (const action of [pin, rename, fork, archive, remove]) {
      if (action === null) continue;
      items.push({
        key: action.name,
        label: action.label,
        icon: action.icon,
        destructive: action.name === 'delete' ? true : undefined,
        onPress: () => {
          onClose();
          void action.run();
        },
      });
    }
  }
  return <ActionMenu visible={row !== null} title={row?.name || UNTITLED} items={items} onClose={onClose} />;
}
