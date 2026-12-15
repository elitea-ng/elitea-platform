/**
 * "Move to folder…" for one conversation of the sidebar's Chats list: the
 * project's chat folders, and "No folder" to take the conversation out of the
 * one that holds it. The choice is made at once (no confirm button), as in a
 * menu; the move itself is `useConversationRail`'s (the web list's hook).
 */
import Dialog from '@mui/material/Dialog';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';

import { t } from '@/shared/i18n';
import { ListRow, ListRows } from '@/shared/ui/list-row';

import type { FolderChoice } from '../lib/conversationMenu';

export interface MoveToFolderDialogProps {
  readonly open: boolean;
  readonly name: string;
  readonly folders: readonly FolderChoice[];
  /** The folder that holds the conversation now; `null` when none does. */
  readonly currentFolderId: string | null;
  readonly onClose: () => void;
  readonly onMove: (folderId: string | null) => void;
}

export function MoveToFolderDialog({ open, name, folders, currentFolderId, onClose, onMove }: MoveToFolderDialogProps): React.JSX.Element {
  const choose = (folderId: string | null): void => {
    onClose();
    if (folderId !== currentFolderId) onMove(folderId);
  };
  return (
    <Dialog open={open} onClose={onClose} fullWidth maxWidth="xs">
      <DialogTitle>{t('desktop.chats.moveTitle', 'Move “{{name}}” to', { name })}</DialogTitle>
      {/* A line under the title, as the menu frame drew before. Side inset 1: a row's text (its own 2) lines up
          with the title's 3, and the selected fill still keeps off the dialog's edges and the line. MUI zeroes the top
          padding of a DialogContent right after a DialogTitle with a two-class rule; `&&` outranks it. */}
      <DialogContent
        sx={(theme) => ({
          '&&': { padding: theme.spacing(1) },
          borderTop: `0.0625rem solid ${theme.vars.palette.border.lines}`,
        })}
      >
        {/* The dialog is named by its title (MUI links them); the list adds no second copy of that name. */}
        <ListRows data-testid="shell-move-to-folder">
          {folders.map((folder) => (
            <ListRow
              key={folder.id}
              primary={folder.name}
              selected={folder.id === currentFolderId}
              onClick={() => choose(folder.id)}
            />
          ))}
          <ListRow
            primary={t('desktop.chats.noFolder', 'No folder')}
            selected={currentFolderId === null}
            onClick={() => choose(null)}
          />
        </ListRows>
      </DialogContent>
    </Dialog>
  );
}
