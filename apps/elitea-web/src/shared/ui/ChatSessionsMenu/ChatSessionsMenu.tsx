/**
 * An embedded chat's past sessions — list, resume, delete.
 *
 * Lifted out of the DeepWiki drawer (#873) when the Inventory Ask panel needed
 * the same surface (issue 3973): both chats are saved by elitea-main as
 * ordinary hidden conversations, one per session, and both offer the reader
 * the same three things — see the sessions, switch to one, remove one. The
 * widgets cannot import each other, so the shared part lives here and each
 * feature keeps only what it knows: how to list, what "resume" adopts, and
 * which route deletes.
 *
 * A session that cannot be resumed (`resumable: false`) is listed and disabled
 * rather than hidden: the reader can still see and delete it.
 *
 * DELETE IS CONFIRMED with `DeleteEntityModal`, the app's standing
 * delete-confirmation surface — a transcript is exactly the kind of thing
 * "click and it's gone" should not apply to.
 */
import { useCallback, useState } from 'react';

import Box from '@mui/material/Box';
import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import HistoryIcon from '@mui/icons-material/History';
import IconButton from '@mui/material/IconButton';
import ListItemText from '@mui/material/ListItemText';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Tooltip from '@mui/material/Tooltip';

import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';

/** One stored session, as the menu needs it. */
export interface ChatSessionSummary {
  readonly id: string;
  readonly name: string;
  readonly updatedAt: string | undefined;
  /** False for a row the chat cannot continue; it stays listed, disabled. */
  readonly resumable: boolean;
}

/** The three strings a chat names its menu with. */
export interface ChatSessionsLabels {
  /** The button's tooltip and accessible name. */
  readonly open: string;
  /** A row's delete button. */
  readonly remove: string;
  /** The confirmation dialog's title. */
  readonly removeTitle: string;
}

export interface ChatSessionsMenuProps<T extends ChatSessionSummary> {
  /** The stored sessions, newest first. Nothing renders when empty. */
  readonly conversations: readonly T[];
  /** The session on screen, marked in the list. */
  readonly currentConversationId: string | undefined;
  readonly onResume: (conversation: T) => void;
  readonly onDelete: (conversation: T) => void;
  readonly disabled: boolean;
  readonly labels: ChatSessionsLabels;
  /**
   * Prefix of every test id: `<prefix>-sessions-button`,
   * `<prefix>-session-option`, `<prefix>-session-delete`,
   * `<prefix>-session-delete-modal`.
   */
  readonly testIdPrefix: string;
}

/** A row's label: the stored name, falling back to the id for one with none. */
function sessionLabel(conversation: ChatSessionSummary): string {
  return conversation.name !== '' ? conversation.name : conversation.id;
}

export function ChatSessionsMenu<T extends ChatSessionSummary>({
  conversations,
  currentConversationId,
  onResume,
  onDelete,
  disabled,
  labels,
  testIdPrefix,
}: ChatSessionsMenuProps<T>): React.JSX.Element | null {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const [pendingDelete, setPendingDelete] = useState<T | null>(null);

  const openMenu = useCallback((event: { currentTarget: HTMLElement }) => {
    setAnchor(event.currentTarget);
  }, []);
  const closeMenu = useCallback(() => {
    setAnchor(null);
  }, []);

  const confirmDelete = useCallback(() => {
    if (pendingDelete === null) return;
    // Closed BEFORE the caller's delete resolves: a list re-fetch that lands
    // while this dialog is still open would otherwise be reading
    // `pendingDelete` against an array that no longer contains it.
    const conversation = pendingDelete;
    setPendingDelete(null);
    closeMenu();
    onDelete(conversation);
  }, [closeMenu, onDelete, pendingDelete]);

  if (conversations.length === 0) return null;

  return (
    <>
      <Tooltip title={labels.open}>
        <span>
          <IconButton
            size="small"
            onClick={openMenu}
            disabled={disabled}
            aria-label={labels.open}
            data-testid={`${testIdPrefix}-sessions-button`}
          >
            <HistoryIcon fontSize="small" />
          </IconButton>
        </span>
      </Tooltip>

      <Menu open={anchor !== null} anchorEl={anchor} onClose={closeMenu}>
        {conversations.map((conversation) => (
          <MenuItem
            key={conversation.id}
            selected={conversation.id === currentConversationId}
            onClick={() => {
              closeMenu();
              onResume(conversation);
            }}
            disabled={!conversation.resumable}
            data-testid={`${testIdPrefix}-session-option`}
          >
            <ListItemText primary={sessionLabel(conversation)} secondary={conversation.updatedAt} />
            <Box
              component="span"
              onClick={(event) => {
                // A delete inside a resume row must not also resume it.
                event.stopPropagation();
                setPendingDelete(conversation);
              }}
            >
              <IconButton
                size="small"
                aria-label={labels.remove}
                data-testid={`${testIdPrefix}-session-delete`}
              >
                <DeleteOutlinedIcon fontSize="small" />
              </IconButton>
            </Box>
          </MenuItem>
        ))}
      </Menu>

      <DeleteEntityModal
        open={pendingDelete !== null}
        onClose={() => {
          setPendingDelete(null);
        }}
        onConfirm={confirmDelete}
        // exactOptionalPropertyTypes: `name` is only added when there is a
        // pending session, rather than passed as an explicit `undefined`.
        {...(pendingDelete ? { name: sessionLabel(pendingDelete) } : {})}
        copy={{ title: labels.removeTitle }}
        data-testid={`${testIdPrefix}-session-delete-modal`}
      />
    </>
  );
}
