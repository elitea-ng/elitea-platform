import { useRef, useState, type MouseEvent, type ReactNode } from 'react';

import ArrowDownwardIcon from '@mui/icons-material/ArrowDownward';
import ArrowUpwardIcon from '@mui/icons-material/ArrowUpward';
import CheckIcon from '@mui/icons-material/Check';
import CreateNewFolderOutlinedIcon from '@mui/icons-material/CreateNewFolderOutlined';
import FolderOpenOutlinedIcon from '@mui/icons-material/FolderOpenOutlined';
import Divider from '@mui/material/Divider';
import IconButton from '@mui/material/IconButton';
import ListItemIcon from '@mui/material/ListItemIcon';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Tooltip from '@mui/material/Tooltip';

import type { EntityFolder } from '@/entities/entity-folder';
import { t } from '@/shared/i18n';

import { FolderNameDialog } from './FolderNameDialog';

interface MoveToFolderControlProps {
  /** The row's entity name, for the control's accessible name. */
  readonly entityName: string;
  readonly folders: readonly EntityFolder[];
  /** The folder the entity sits in now; undefined at the root. */
  readonly current: EntityFolder | undefined;
  /** The chosen folder id, or null for the root. */
  readonly onMove: (folderId: string | null) => void;
  /**
   * "Create folder" in the menu: asks for a name, then creates the folder and moves the entity into it. Resolves with the server's
   * refusal (shown in the dialog, which stays open) or undefined when the dialog may close. Absent: no entry (no create permission).
   */
  readonly onCreate?: ((name: string) => Promise<string | undefined>) | undefined;
  /** Inside the open folder in its own order: Move up / Move down, the keyboard-free twin of a drag. */
  readonly step?: StepControl | undefined;
}

export interface StepControl {
  readonly canUp: boolean;
  readonly canDown: boolean;
  readonly onStep: (direction: 'up' | 'down') => void;
}

/**
 * "Move to folder" on one row: a button that opens the project's folders of
 * this list, the current one ticked, plus a way back to the root. It sits
 * inside a clickable card or row, so its clicks never reach the card.
 */
export function MoveToFolderControl({ entityName, folders, current, onMove, onCreate, step }: MoveToFolderControlProps): ReactNode {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const [naming, setNaming] = useState(false);
  const [busy, setBusy] = useState(false);
  // A second Enter in the same tick must not create the folder twice: `busy` updates only on the next render.
  const submitting = useRef(false);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const closeNaming = (): void => {
    setNaming(false);
    setRefusal(undefined);
  };
  const submitName = (name: string): void => {
    if (onCreate === undefined || submitting.current) return;
    submitting.current = true;
    setBusy(true);
    void onCreate(name)
      .then((message) => {
        if (message === undefined) closeNaming();
        else setRefusal(message);
      })
      .finally(() => {
        submitting.current = false;
        setBusy(false);
      });
  };
  const label = t('widgets.entityFolders.moveTo', 'Move {{name}} to a folder', { name: entityName });
  const close = (): void => {
    setAnchor(null);
  };
  const choose = (folderId: string | null): void => {
    close();
    onMove(folderId);
  };
  return (
    <>
      <Tooltip title={t('widgets.entityFolders.moveToShort', 'Move to folder')}>
        <IconButton
          size="small"
          aria-label={label}
          aria-haspopup="menu"
          data-testid="move-to-folder-button"
          onClick={(event: MouseEvent<HTMLElement>) => {
            event.stopPropagation();
            setAnchor(event.currentTarget);
          }}
        >
          <FolderOpenOutlinedIcon fontSize="small" />
        </IconButton>
      </Tooltip>
      <Menu
        anchorEl={anchor}
        open={anchor !== null}
        onClose={close}
        // A portal's events still bubble through React to the card behind it.
        onClick={(event) => {
          event.stopPropagation();
        }}
        slotProps={{ list: { 'aria-label': label } }}
      >
        {step !== undefined && stepItems(step, close)}
        {folders.length === 0 && (
          <MenuItem disabled>
            {t('widgets.entityFolders.noneYet', 'No folders yet. Create one in the Filters panel.')}
          </MenuItem>
        )}
        {folders.map((folder) => (
          <MenuItem
            key={folder.id}
            selected={folder.id === current?.id}
            data-testid="move-to-folder-option"
            onClick={() => {
              choose(folder.id);
            }}
          >
            {folder.id === current?.id && (
              <ListItemIcon>
                <CheckIcon fontSize="small" />
              </ListItemIcon>
            )}
            {folder.name}
          </MenuItem>
        ))}
        {current !== undefined && (
          <MenuItem
            data-testid="move-to-root-option"
            onClick={() => {
              choose(null);
            }}
          >
            {t('widgets.entityFolders.removeFromFolder', 'Remove from folder')}
          </MenuItem>
        )}
        {onCreate !== undefined && <Divider />}
        {onCreate !== undefined && (
          <MenuItem
            data-testid="move-to-create-option"
            onClick={() => {
              close();
              setNaming(true);
            }}
          >
            <ListItemIcon>
              <CreateNewFolderOutlinedIcon fontSize="small" />
            </ListItemIcon>
            {t('widgets.entityFolders.createAndMove', 'Create folder')}
          </MenuItem>
        )}
      </Menu>
      {naming && (
        // The dialog is a portal, but its clicks and keys still bubble through React to the card behind it.
        <span
          role="presentation"
          onClick={(event) => {
            event.stopPropagation();
          }}
          onKeyDown={(event) => {
            event.stopPropagation();
          }}
        >
          <FolderNameDialog
            open
            initialName=""
            title={t('widgets.entityFolders.createAndMoveTitle', 'New folder for {{name}}', { name: entityName })}
            confirmText={t('widgets.entityFolders.createAndMoveConfirm', 'Create and move')}
            errorMessage={refusal}
            busy={busy}
            onClose={closeNaming}
            onSubmit={submitName}
          />
        </span>
      )}
    </>
  );
}

/** Move up and Move down, then a divider before the folders: an array, as the Menu walks its direct children (no fragment, no wrapper). */
function stepItems(step: StepControl, onDone: () => void): ReactNode[] {
  const choose = (direction: 'up' | 'down'): void => {
    onDone();
    step.onStep(direction);
  };
  return [
    <MenuItem
      key="up"
      disabled={!step.canUp}
      data-testid="move-up-option"
      onClick={() => {
        choose('up');
      }}
    >
      <ListItemIcon>
        <ArrowUpwardIcon fontSize="small" />
      </ListItemIcon>
      {t('widgets.entityFolders.moveUp', 'Move up')}
    </MenuItem>,
    <MenuItem
      key="down"
      disabled={!step.canDown}
      data-testid="move-down-option"
      onClick={() => {
        choose('down');
      }}
    >
      <ListItemIcon>
        <ArrowDownwardIcon fontSize="small" />
      </ListItemIcon>
      {t('widgets.entityFolders.moveDown', 'Move down')}
    </MenuItem>,
    <Divider key="divider" />,
  ];
}
