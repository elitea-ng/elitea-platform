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
 * A session that cannot be resumed (`resumable: false`) is listed and marked
 * `aria-disabled` rather than hidden: the reader can still see and delete it.
 * It is not the MUI `disabled` item: that one cannot take focus and ignores
 * the pointer, so the row could neither be reached by keyboard nor deleted.
 *
 * DELETE IS NOT A BUTTON INSIDE THE ROW. A row is a `menuitem`, a widget role
 * whose children are not interactive (WAI-ARIA; axe's `nested-interactive`),
 * and a button in it could not be reached: Tab closes the menu. So the row
 * itself carries the second action, as a key: **Delete** (or Backspace) on the
 * focused row asks to delete it (`aria-keyshortcuts`). For the pointer the
 * trash icon stays in the row, as a hidden-from-assistive-technology click
 * target of that same action, so the look is unchanged. A screen reader on a
 * touch device has no key, so each row has a sibling menu item, hidden from
 * sight and out of the arrow-key order (no `tabindex`), named "Delete the
 * chat: <name>": its swipe reaches it and a double tap runs the action. The
 * keyboard, pointer and touch paths all end in the same confirmation.
 *
 * DELETE IS CONFIRMED with `DeleteEntityModal`, the app's standing
 * delete-confirmation surface — a transcript is exactly the kind of thing
 * "click and it's gone" should not apply to.
 */
import { useCallback, useId, useState } from 'react';

import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import HistoryIcon from '@mui/icons-material/History';
import IconButton from '@mui/material/IconButton';
import ListItemText from '@mui/material/ListItemText';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import type { Theme } from '@mui/material/styles';

import { visuallyHidden } from '@/shared/lib/visuallyHidden';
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
  /** A row's delete icon: its tooltip for the pointer. The keyboard deletes with the Delete key. */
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

/** The keys that ask to delete the focused row. */
const DELETE_KEYS: ReadonlySet<string> = new Set(['Delete', 'Backspace']);

/** What MUI's `disabled` item looks like, for a row that stays focusable: dimmed, no hover fill, no pointer cursor. */
const NOT_RESUMABLE_ROW_SX = {
  opacity: (theme: Theme) => theme.vars.palette.action.disabledOpacity,
  cursor: 'default',
  '&:hover': { backgroundColor: 'transparent' },
} as const;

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
  const removeHintId = useId();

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

      {/* One hidden hint every row points at, so a screen reader announces the delete action with the row. Outside the menu list so it is not a list child. */}
      <span id={removeHintId} hidden>
        {labels.remove}
      </span>

      {/* disabledItemsFocusable: arrow keys must stop on a row that cannot continue, so it can be deleted. */}
      <Menu open={anchor !== null} anchorEl={anchor} onClose={closeMenu} slotProps={{ list: { disabledItemsFocusable: true } }}>
        {conversations.flatMap((conversation) => [
          <MenuItem
            key={conversation.id}
            selected={conversation.id === currentConversationId}
            aria-disabled={conversation.resumable ? undefined : true}
            aria-keyshortcuts="Delete"
            aria-describedby={removeHintId}
            onClick={() => {
              if (!conversation.resumable) return;
              closeMenu();
              onResume(conversation);
            }}
            onKeyDown={(event) => {
              if (!DELETE_KEYS.has(event.key) || event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
              event.preventDefault();
              event.stopPropagation();
              setPendingDelete(conversation);
            }}
            sx={conversation.resumable ? undefined : NOT_RESUMABLE_ROW_SX}
            data-testid={`${testIdPrefix}-session-option`}
          >
            <ListItemText primary={sessionLabel(conversation)} secondary={conversation.updatedAt} />
            <IconButton
              component="span"
              size="small"
              // Pointer-only: the keyboard asks through the row (Delete key).
              aria-hidden
              tabIndex={-1}
              title={labels.remove}
              onClick={(event) => {
                // A delete inside a resume row must not also resume it.
                event.stopPropagation();
                setPendingDelete(conversation);
              }}
              data-testid={`${testIdPrefix}-session-delete`}
            >
              <DeleteOutlinedIcon fontSize="small" />
            </IconButton>
          </MenuItem>,
          // For assistive technology without a keyboard. No `tabindex`: the menu's arrow keys skip it.
          <Box
            key={`${conversation.id}-delete`}
            component="li"
            role="menuitem"
            aria-label={`${labels.remove}: ${sessionLabel(conversation)}`}
            onClick={() => {
              setPendingDelete(conversation);
            }}
            sx={visuallyHidden}
            data-testid={`${testIdPrefix}-session-delete-assistive`}
          />,
        ])}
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
